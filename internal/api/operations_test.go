package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/itswl/quotapulse/internal/core"
	"github.com/itswl/quotapulse/internal/store"
)

// call posts to an operation and returns the status, the outcome header and
// the body.
func (c *client) call(name string, input any) (int, string, []byte) {
	c.t.Helper()
	raw, _ := json.Marshal(input)
	req, err := http.NewRequest("POST", c.site.server.URL+"/api/v1/ops/"+name, strings.NewReader(string(raw)))
	if err != nil {
		c.t.Fatal(err)
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	for key, value := range c.headers {
		req.Header.Set(key, value)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	var body json.RawMessage
	_ = json.NewDecoder(resp.Body).Decode(&body)
	return resp.StatusCode, resp.Header.Get("X-QuotaPulse-Outcome"), body
}

func TestTheCatalogShowsWhatACallerMayCall(t *testing.T) {
	s := newSite(t)
	type entry struct {
		Name, Grant string
		Rehearsable bool
		Input       map[string]any
	}
	var listing struct {
		Items []entry
		You   core.Actor
	}
	reader := s.withToken(core.ScopeRead)
	reader.get("/api/v1/ops", &listing)
	names := map[string]entry{}
	for _, e := range listing.Items {
		names[e.Name] = e
	}
	if _, ok := names["attention"]; !ok || names["attention"].Input["type"] != "object" {
		t.Fatalf("a reader's catalog lacks attention: %+v", names["attention"])
	}
	if _, ok := names["add_date"]; ok {
		t.Fatal("a reader is offered add_date")
	}
	if listing.You.Kind != core.ActorAgent || listing.You.Name != "t-read" {
		t.Errorf("you = %+v", listing.You)
	}

	asker := s.asAgent("asker", []string{core.ScopeRead}, []string{core.ScopeAdmin})
	asker.get("/api/v1/ops", &listing)
	for _, e := range listing.Items {
		if e.Name == "update_settings" && e.Grant != "proposal" {
			t.Errorf("update_settings for an asker: %+v", e)
		}
	}
	var everything struct{ Items []entry }
	reader.get("/api/v1/ops?all=1", &everything)
	if len(everything.Items) <= len(names) {
		t.Errorf("?all=1 lists %d, the reader's own %d", len(everything.Items), len(names))
	}
	var one entry
	reader.get("/api/v1/ops/update_meter", &one)
	if !one.Rehearsable || one.Grant != "" {
		t.Errorf("update_meter = %+v", one)
	}
}

func TestOperationsOverHTTP(t *testing.T) {
	s := newSite(t)
	agent := s.asAgent("bot", []string{core.ScopeRead, core.ScopeAct}, []string{core.ScopeAdmin})

	// A read answers its own shape, as it is.
	status, outcome, body := agent.call("whoami", nil)
	if status != 200 || outcome != "done" || !strings.Contains(string(body), `"name":"bot"`) {
		t.Fatalf("whoami: %d %s %s", status, outcome, body)
	}
	// A change is done.
	status, outcome, body = agent.call("add_date", map[string]any{"title": "Rent", "freq": "monthly", "day": 1, "reason": "monthly rent"})
	if status != 200 || outcome != "done" || !strings.Contains(string(body), `"title":"Rent"`) {
		t.Fatalf("add_date: %d %s %s", status, outcome, body)
	}
	// A rehearsal changes nothing and says so.
	status, outcome, body = agent.call("update_date", map[string]any{"date": "Rent", "rule": map[string]any{"freq": "monthly", "day": 2}, "dry_run": true})
	if status != 200 || outcome != "rehearsed" || !strings.Contains(string(body), `"dry_run":true`) || !strings.Contains(string(body), `"field":"schedule.day"`) {
		t.Fatalf("a rehearsal: %d %s %s", status, outcome, body)
	}
	// What it may only propose waits for the person: 202.
	status, outcome, body = agent.call("update_settings", map[string]any{"timezone": "Asia/Tokyo"})
	if status != 202 || outcome != "proposed" || !strings.Contains(string(body), `"proposed":true`) {
		t.Fatalf("a proposal: %d %s %s", status, outcome, body)
	}
	// What it may not touch says so, and what to do instead.
	status, _, body = s.withToken(core.ScopeRead).call("add_date", map[string]any{"title": "x", "freq": "once", "date": "2030-01-01"})
	if status != 403 || errorCode(body) != "forbidden" || !strings.Contains(string(body), `"hint"`) || !strings.Contains(string(body), `"scope":"act"`) {
		t.Fatalf("forbidden: %d %s", status, body)
	}
	status, _, body = agent.call("ackowledge", nil)
	if status != 404 || errorCode(body) != "unknown_operation" || !strings.Contains(string(body), "acknowledge") {
		t.Fatalf("a misspelt operation: %d %s", status, body)
	}
	status, _, body = agent.call("add_date", map[string]any{"title": "x", "freq": "once", "colour": "red"})
	if status != 400 || !strings.Contains(string(body), "colour") {
		t.Fatalf("an unknown field: %d %s", status, body)
	}

	// The dashboard's routes refuse a proposal-only caller with a hint, and
	// the person's own changes are written down as theirs.
	status, body = agent.do("PATCH", "/api/v1/settings", map[string]any{"language": "zh"})
	if status != 403 || !strings.Contains(string(body), "propose") {
		t.Fatalf("a proposal-only caller on a dashboard route: %d %s", status, body)
	}
	person := s.signedIn()
	if status, body := person.do("POST", "/api/v1/reminders", map[string]any{
		"title": "Gym", "rule": map[string]any{"freq": "monthly", "day": 3},
	}); status != 201 {
		t.Fatalf("a dashboard write: %d %s", status, body)
	}
	events, err := s.engine.Events(t.Context(), store.EventFilter{Types: []string{"date."}, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 || !events[0].Actor.IsPerson() || events[0].Actor.Via != core.ViaDashboard || events[0].SubjectName != "Gym" ||
		events[1].Actor.Name != "bot" || events[1].Actor.Via != core.ViaAPI || events[1].Note != "monthly rent" {
		t.Fatalf("log = %+v", events)
	}
}

func TestARetriedRequestIsAnsweredOnce(t *testing.T) {
	s := newSite(t)
	agent := s.withToken(core.ScopeRead, core.ScopeAct)
	agent.headers = map[string]string{"Idempotency-Key": "add-rent-1"}
	for range 3 {
		if status, _, body := agent.call("add_date", map[string]any{"title": "Rent", "freq": "monthly", "day": 1}); status != 200 {
			t.Fatalf("add_date: %d %s", status, body)
		}
	}
	if all, _ := s.engine.Reminders(t.Context(), "en"); len(all) != 1 {
		t.Fatalf("%d dates from one request retried", len(all))
	}

	// A retried delete is answered as the first was: no content.
	all, _ := s.engine.Reminders(t.Context(), "en")
	admin := s.withToken(core.ScopeAdmin)
	admin.headers = map[string]string{"Idempotency-Key": "drop-rent-1"}
	for range 2 {
		if status, body := admin.do("DELETE", "/api/v1/reminders/"+all[0].ID, nil); status != 204 {
			t.Fatalf("delete: %d %s", status, body)
		}
	}
}

func TestOneXTokensRoutesStillWork(t *testing.T) {
	s := newSite(t)
	admin := s.signedIn()
	status, body := admin.do("POST", "/api/v1/tokens", map[string]any{"name": "reporter", "scopes": []string{"ingest"}})
	if status != 201 || !strings.Contains(string(body), `"token":"qp_`) {
		t.Fatalf("create: %d %s", status, body)
	}
	var created struct{ ID, Token string }
	_ = json.Unmarshal(body, &created)
	agent, ok := s.engine.Authenticate(t.Context(), created.Token)
	if !ok || agent.Kind != core.AgentKindIntegration {
		t.Fatalf("the token is an integration: %+v %v", agent, ok)
	}
	var list struct{ Items []struct{ ID, Name string } }
	admin.get("/api/v1/tokens", &list)
	if len(list.Items) != 1 || list.Items[0].Name != "reporter" {
		t.Fatalf("list = %+v", list)
	}
	if status, _ := admin.do("DELETE", "/api/v1/tokens/"+created.ID, nil); status != 204 {
		t.Fatalf("delete: %d", status)
	}
	if _, ok := s.engine.Authenticate(t.Context(), created.Token); ok {
		t.Fatal("a deleted token still works")
	}
}
