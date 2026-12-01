package ops

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/itswl/quotapulse/internal/core"
	"github.com/itswl/quotapulse/internal/engine"
	"github.com/itswl/quotapulse/internal/secret"
	"github.com/itswl/quotapulse/internal/store"
)

var ctx = context.Background()

// bench is a QuotaPulse with its catalog, a clock that moves when told to,
// the person, and whichever agents a test makes.
type bench struct {
	t      *testing.T
	e      *engine.Engine
	o      *Ops
	now    time.Time
	person Principal
}

func newBench(t *testing.T) *bench {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "quotapulse.db"), secret.FromPassphrase("test"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	b := &bench{t: t, now: time.Date(2026, 11, 16, 2, 0, 0, 0, time.UTC), person: Person(core.ViaDashboard)}
	b.e = engine.New(engine.Options{Store: st, Log: quiet, Now: func() time.Time { return b.now }})
	settings, _ := b.e.Settings(ctx)
	settings.Timezone, settings.BaseCurrency = "Asia/Shanghai", "CNY"
	settings.Quiet.Enabled, settings.Digest.Enabled = false, false
	if _, err := b.e.UpdateSettings(ctx, settings); err != nil {
		t.Fatal(err)
	}
	b.o = New(b.e, quiet)
	return b
}

func (b *bench) agent(name, kind string, scopes, propose []string) Principal {
	b.t.Helper()
	a, err := b.e.CreateAgent(ctx, engine.AgentInput{Name: &name, Kind: &kind, Scopes: &scopes, Propose: &propose})
	if err != nil {
		b.t.Fatal(err)
	}
	return AgentPrincipal(a.Agent, core.ViaMCP)
}

// do calls an operation with an input as a map.
func (b *bench) do(p Principal, op string, input map[string]any) (Result, error) {
	b.t.Helper()
	raw, _ := json.Marshal(input)
	return b.o.Do(ctx, p, op, raw, Options{Lang: "en"})
}

// ok calls an operation that must succeed, and decodes its answer.
func ok[T any](b *bench, p Principal, op string, input map[string]any) (T, Result) {
	b.t.Helper()
	res, err := b.do(p, op, input)
	if err != nil {
		b.t.Fatalf("%s: %v", op, err)
	}
	var out T
	raw, _ := json.Marshal(res.Output)
	if err := json.Unmarshal(raw, &out); err != nil {
		b.t.Fatalf("%s: %v in %s", op, err, raw)
	}
	return out, res
}

// refused calls an operation that must fail with a code.
func (b *bench) refused(p Principal, op string, input map[string]any, code string) *Error {
	b.t.Helper()
	_, err := b.do(p, op, input)
	var e *Error
	if !errors.As(AsError(err, nil), &e) || err == nil || e.Code != code {
		b.t.Fatalf("%s: err = %v, want code %s", op, err, code)
	}
	return e
}

// running opens a warning — runs out in about four days — on a pushed meter.
func (b *bench) running(key string) {
	b.t.Helper()
	at := func(h int) *time.Time { t := b.now.Add(time.Duration(h) * time.Hour); return &t }
	value := func(v float64) *float64 { return &v }
	_, err := b.e.Ingest(ctx, []engine.Push{
		{Meter: key, Kind: core.Balance, Unit: "CNY", Value: value(59.2), At: at(-48)},
		{Meter: key, Value: value(49.6), At: at(-24)},
		{Meter: key, Value: value(40)},
	})
	if err != nil {
		b.t.Fatal(err)
	}
}

func (b *bench) open() []core.Incident {
	b.t.Helper()
	open, err := b.e.Store().OpenIncidents(ctx)
	if err != nil {
		b.t.Fatal(err)
	}
	return open
}

func (b *bench) log() []core.Event {
	b.t.Helper()
	events, err := b.e.Events(ctx, store.EventFilter{Forward: true, Limit: 500})
	if err != nil {
		b.t.Fatal(err)
	}
	return events
}

func typesOf(events []core.Event) []string {
	var out []string
	for _, e := range events {
		out = append(out, e.Type)
	}
	return out
}

// ---------- the catalog ----------

var snake = regexp.MustCompile(`^[a-z][a-z_]*[a-z]$`)

func TestTheCatalogIsWhole(t *testing.T) {
	b := newBench(t)
	seen := map[string]bool{}
	for _, op := range b.o.All() {
		switch {
		case seen[op.Name]:
			t.Errorf("%s twice", op.Name)
		case !snake.MatchString(op.Name):
			t.Errorf("%s is not a tool name", op.Name)
		case op.Title == "" || op.TitleZH == "" || len(op.Summary) < 30 || op.Group == "":
			t.Errorf("%s is not described: %+v", op.Name, op)
		case op.Scope == "":
			t.Errorf("%s needs no scope", op.Name)
		case op.InputSchema() == nil || op.InputSchema().Type != "object":
			t.Errorf("%s has no input schema", op.Name)
		}
		seen[op.Name] = true
		props := op.InputSchema().Properties
		if op.Writes() {
			if props[fieldReason] == nil {
				t.Errorf("%s changes something but takes no reason", op.Name)
			}
			if (props[fieldDryRun] != nil) != op.Atomic {
				t.Errorf("%s: dry_run offered = %v, atomic = %v", op.Name, props[fieldDryRun] != nil, op.Atomic)
			}
			if op.OutputSchema() != nil {
				t.Errorf("%s changes something and so answers in several shapes; it declares one", op.Name)
			}
		} else {
			if props[fieldReason] != nil || props[fieldDryRun] != nil {
				t.Errorf("%s only reads but takes reason or dry_run", op.Name)
			}
			if op.OutputSchema() == nil {
				t.Errorf("%s reads but declares no output", op.Name)
			}
		}
		destroys := strings.HasPrefix(op.Name, "delete_") || strings.HasPrefix(op.Name, "remove_")
		if destroys != (op.Effect == Destroys) {
			t.Errorf("%s: effect %s", op.Name, op.Effect)
		}
	}
	// What the person decides is not an agent's to call, and what only an
	// agent does is not offered to the person.
	agent := b.agent("bot", core.AgentKindAgent, []string{core.ScopeAdmin}, nil)
	for _, op := range b.o.For(agent) {
		if op.Audience == PeopleOnly {
			t.Errorf("%s is offered to an agent", op.Name)
		}
	}
	for _, op := range b.o.For(b.person) {
		if op.Audience == AgentsOnly {
			t.Errorf("%s is offered to the person", op.Name)
		}
	}
}

func TestGrantsDecideWhatEachCallerMayCall(t *testing.T) {
	b := newBench(t)
	reader := b.agent("reader", core.AgentKindAgent, []string{core.ScopeRead}, nil)
	asker := b.agent("asker", core.AgentKindAgent, []string{core.ScopeRead, core.ScopeAct}, []string{core.ScopeAdmin})
	op := func(name string) *Op { o, _ := b.o.Lookup(name); return o }
	for _, c := range []struct {
		who  Principal
		op   string
		want Grant
	}{
		{reader, "attention", Direct}, {reader, "add_date", Denied}, {reader, "update_settings", Denied},
		{asker, "add_date", Direct}, {asker, "update_settings", ByProposal}, {asker, "get_system", Denied},
		{asker, "approve_proposal", Denied}, {asker, "propose", Direct},
		{b.person, "update_settings", Direct}, {b.person, "approve_proposal", Direct}, {b.person, "propose", Denied},
		{b.person, "hand_over", Denied},
	} {
		if got := c.who.GrantFor(op(c.op)); got != c.want {
			t.Errorf("%s → %s: %q, want %q", c.who.Actor.Name, c.op, got, c.want)
		}
	}
	e := b.refused(reader, "add_date", map[string]any{"title": "x", "freq": "once", "date": "2030-01-01"}, CodeForbidden)
	if e.Scope != core.ScopeAct || !strings.Contains(e.Hint, "Settings → Agents") {
		t.Errorf("refusal = %+v", e)
	}
}

func TestInputIsCheckedBeforeAnythingHappens(t *testing.T) {
	b := newBench(t)
	if e := b.refused(b.person, "add_date", map[string]any{"title": "x", "freq": "once", "date": "2030-01-01", "colour": "red"}, CodeInvalid); !strings.Contains(e.Message, "colour") {
		t.Errorf("an unknown field: %+v", e)
	}
	if e := b.refused(b.person, "add_date", map[string]any{"title": 7, "freq": "once"}, CodeInvalid); !strings.Contains(e.Message, "title") {
		t.Errorf("a wrong type: %+v", e)
	}
	b.refused(b.person, "add_date", map[string]any{"title": "x", "freq": "once", "date": "2030-01-01", "reason": strings.Repeat("why ", 300)}, CodeInvalid)
	if e := b.refused(b.person, "ack", nil, CodeUnknown); !strings.Contains(e.Hint, "acknowledge") {
		t.Errorf("an unknown operation: %+v", e)
	}
}

// ---------- the log ----------

func TestEveryChangeIsWrittenDownWithWhoWhyAndWhat(t *testing.T) {
	b := newBench(t)
	bot := b.agent("bot", core.AgentKindAgent, []string{core.ScopeRead, core.ScopeAct}, nil)
	added, _ := ok[struct{ Date struct{ ID string } }](b, bot, "add_date", map[string]any{
		"title": "Mom", "kind": "birthday", "freq": "yearly", "month": 10, "day": 9, "reason": "she asked me to remember",
	})
	ok[map[string]any](b, b.person, "update_date", map[string]any{"date": "Mom", "lead_days": []int{3, 0}})

	log := b.log()
	if len(log) != 2 {
		t.Fatalf("log = %v", typesOf(log))
	}
	first, second := log[0], log[1]
	if first.Type != "date.added" || !first.Actor.Same(bot.Actor) || first.Actor.Via != core.ViaMCP ||
		first.Note != "she asked me to remember" || first.SubjectID != added.Date.ID || first.Data["created"] != true {
		t.Errorf("added = %+v", first)
	}
	changes, _ := second.Data["changes"].([]any)
	if second.Type != "date.updated" || !second.Actor.IsPerson() || len(changes) == 0 {
		t.Fatalf("updated = %+v", second)
	}
	if field := changes[0].(map[string]any)["field"]; field != "lead_days" {
		t.Errorf("changes = %v", changes)
	}

	// Read back as the person reads it, and as an agent does.
	asPerson, _ := ok[listActivityOut](b, b.person, "list_activity", nil)
	if len(asPerson.Events) != 2 || asPerson.Events[0].By != "You" || asPerson.Events[1].By != "bot" ||
		!strings.Contains(asPerson.Events[1].Summary, "Add a date · Mom") {
		t.Fatalf("as the person = %+v", asPerson.Events)
	}
	asAgent, _ := ok[listActivityOut](b, bot, "list_activity", map[string]any{"actor": "person"})
	if len(asAgent.Events) != 1 || asAgent.Events[0].By != "the owner" || len(asAgent.Events[0].Changes) == 0 {
		t.Fatalf("as the agent = %+v", asAgent.Events)
	}
	if byBot, _ := ok[listActivityOut](b, b.person, "list_activity", map[string]any{"actor": "bot"}); len(byBot.Events) != 1 {
		t.Errorf("by the bot = %+v", byBot.Events)
	}
}

func TestTheFeedReadsOnFromWhereAnAgentLeftOff(t *testing.T) {
	b := newBench(t)
	bot := b.agent("bot", core.AgentKindAgent, []string{core.ScopeRead}, nil)
	first, _ := ok[changesOut](b, bot, "changes", nil)
	if len(first.Events) != 0 {
		t.Fatalf("a new agent's feed starts at the present: %+v", first.Events)
	}
	ok[map[string]any](b, b.person, "add_date", map[string]any{"title": "Rent", "freq": "monthly", "day": 1})
	second, _ := ok[changesOut](b, bot, "changes", nil)
	if len(second.Events) != 1 || second.Events[0].Type != "date.added" || second.Cursor != second.Events[0].ID {
		t.Fatalf("second = %+v", second)
	}
	if third, _ := ok[changesOut](b, bot, "changes", nil); len(third.Events) != 0 || third.Cursor != second.Cursor {
		t.Fatalf("the feed showed it twice: %+v", third)
	}
	// From an explicit place, without moving the agent's own.
	again, _ := ok[changesOut](b, bot, "changes", map[string]any{"after": 0})
	if len(again.Events) != 1 {
		t.Fatalf("from the start = %+v", again)
	}

	// A long poll wakes when something happens, not when it times out.
	done := make(chan changesOut, 1)
	go func() {
		out, _ := ok[changesOut](b, bot, "changes", map[string]any{"wait": 20})
		done <- out
	}()
	time.Sleep(200 * time.Millisecond)
	ok[map[string]any](b, b.person, "add_date", map[string]any{"title": "Gym", "freq": "monthly", "day": 2})
	select {
	case out := <-done:
		if len(out.Events) != 1 || out.Events[0].Subject.Name != "Gym" {
			t.Fatalf("woken with %+v", out.Events)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the long poll did not wake")
	}
	b.refused(bot, "changes", map[string]any{"wait": 600}, CodeInvalid)
}

// ---------- proposals ----------

func TestAChangeAnAgentMayOnlyProposeWaitsForThePerson(t *testing.T) {
	b := newBench(t)
	asker := b.agent("asker", core.AgentKindAgent, []string{core.ScopeRead, core.ScopeAct}, []string{core.ScopeAdmin})
	out, res := ok[ProposedOut](b, asker, "update_settings", map[string]any{"timezone": "Asia/Tokyo", "reason": "the user moved"})
	if res.Outcome != Proposed || !out.Proposed || out.Proposal.State != core.ProposalPending || out.Proposal.Would == "" {
		t.Fatalf("proposed = %+v", out)
	}
	if settings, _ := b.e.Settings(ctx); settings.Timezone != "Asia/Shanghai" {
		t.Fatal("a proposal changed the settings before anyone approved it")
	}
	// Rehearsing what it may only ask for changes nothing and asks nothing.
	rehearsal, rehearsed := ok[Rehearsal](b, asker, "update_settings", map[string]any{"anomaly": false, "dry_run": true})
	if rehearsed.Outcome != Rehearsed || !rehearsal.DryRun || rehearsal.Would != "Would change 1 setting." {
		t.Fatalf("a dry run of a proposal-only change = %s %+v", rehearsed.Outcome, rehearsal)
	}
	if pending, _ := b.e.Proposals(ctx, store.ProposalFilter{State: core.ProposalPending}); len(pending) != 1 {
		t.Fatalf("a dry run made a proposal: %d waiting", len(pending))
	}
	var tz *Change
	for i := range out.Proposal.Changes {
		if out.Proposal.Changes[i].Field == "timezone" {
			tz = &out.Proposal.Changes[i]
		}
	}
	if tz == nil || tz.Before != "Asia/Shanghai" || tz.After != "Asia/Tokyo" {
		t.Fatalf("the rehearsal = %+v", out.Proposal.Changes)
	}

	// The person is asked: an approval incident, and in their inbox.
	open := b.open()
	if len(open) != 1 || open[0].Kind != core.IncidentApproval {
		t.Fatalf("open = %+v", open)
	}
	inbox, _ := ok[inboxOut](b, b.person, "inbox", nil)
	if len(inbox.Asks) != 1 || inbox.Asks[0].ID != out.Proposal.ID || inbox.Asks[0].Reason != "the user moved" {
		t.Fatalf("inbox = %+v", inbox)
	}
	incident, _ := ok[getIncidentOut](b, b.person, "get_incident", map[string]any{"incident": open[0].ID})
	if incident.Proposal == nil || !strings.Contains(strings.Join(incident.Can, ","), "approve_proposal") {
		t.Fatalf("the approval's page = %+v", incident)
	}

	approved, _ := ok[proposalOut](b, b.person, "approve_proposal", map[string]any{"proposal": out.Proposal.ID, "note": "ok"})
	if approved.Proposal.State != core.ProposalApproved || approved.Proposal.DecidedBy == nil || !approved.Proposal.DecidedBy.IsPerson() {
		t.Fatalf("approved = %+v", approved.Proposal)
	}
	if settings, _ := b.e.Settings(ctx); settings.Timezone != "Asia/Tokyo" {
		t.Fatal("approving did not carry it out")
	}
	if len(b.open()) != 0 {
		t.Fatal("the approval stayed open")
	}
	// The change is the agent's, approved by the person.
	var made core.Event
	for _, e := range b.log() {
		if e.Type == "settings.updated" {
			made = e
		}
	}
	if !made.Actor.Same(asker.Actor) || made.Data["approved"] != true || made.Note != "the user moved" {
		t.Fatalf("the change = %+v", made)
	}
	// The agent learns how it ended from its feed.
	feed, _ := ok[changesOut](b, asker, "changes", map[string]any{"after": 0, "types": []string{"proposal."}})
	if got := feed.Events; len(got) != 2 || got[0].Type != core.EventProposalCreated || got[1].Type != core.EventProposalApproved || got[1].Note != "ok" {
		t.Fatalf("feed = %+v", got)
	}
	b.refused(b.person, "approve_proposal", map[string]any{"proposal": out.Proposal.ID}, CodeAlreadyDecided)
}

func TestARejectedOrWithdrawnProposalChangesNothing(t *testing.T) {
	b := newBench(t)
	asker := b.agent("asker", core.AgentKindAgent, []string{core.ScopeRead}, []string{core.ScopeAdmin})
	other := b.agent("other", core.AgentKindAgent, []string{core.ScopeRead}, nil)
	first, _ := ok[ProposedOut](b, asker, "update_settings", map[string]any{"runway_days": 30})
	second, _ := ok[ProposedOut](b, asker, "update_settings", map[string]any{"runway_days": 2})

	b.refused(asker, "reject_proposal", map[string]any{"proposal": first.Proposal.ID}, CodeForbidden)
	rejected, _ := ok[proposalOut](b, b.person, "reject_proposal", map[string]any{"proposal": first.Proposal.ID, "note": "too long"})
	if rejected.Proposal.State != core.ProposalRejected || rejected.Proposal.DecisionNote != "too long" {
		t.Fatalf("rejected = %+v", rejected.Proposal)
	}
	b.refused(other, "withdraw_proposal", map[string]any{"proposal": second.Proposal.ID}, CodeProposalNotYours)
	withdrawn, _ := ok[proposalOut](b, asker, "withdraw_proposal", map[string]any{"proposal": second.Proposal.ID})
	if withdrawn.Proposal.State != core.ProposalWithdrawn {
		t.Fatalf("withdrawn = %+v", withdrawn.Proposal)
	}
	if settings, _ := b.e.Settings(ctx); settings.RunwayDays != 7 {
		t.Fatal("a proposal that was not approved changed something")
	}
	if len(b.open()) != 0 {
		t.Fatal("an approval stayed open")
	}
	list, _ := ok[listProposalsOut](b, b.person, "list_proposals", map[string]any{"state": "decided"})
	if len(list.Proposals) != 2 {
		t.Fatalf("decided = %+v", list.Proposals)
	}
}

func TestAnApprovalThatCanNoLongerBeCarriedOutFails(t *testing.T) {
	b := newBench(t)
	asker := b.agent("asker", core.AgentKindAgent, []string{core.ScopeRead}, []string{core.ScopeAct})
	ok[map[string]any](b, b.person, "add_date", map[string]any{"title": "Gym", "freq": "monthly", "day": 2})
	proposed, _ := ok[ProposedOut](b, asker, "delete_date", map[string]any{"date": "Gym", "reason": "cancelled"})
	if proposed.Proposal.Subject == nil || proposed.Proposal.Subject.Name != "Gym" || !strings.Contains(proposed.Proposal.Would, "remove Gym") {
		t.Fatalf("proposed = %+v", proposed.Proposal)
	}
	// The person deletes it themselves in the meantime.
	ok[map[string]any](b, b.person, "delete_date", map[string]any{"date": "Gym"})
	out, _ := ok[proposalOut](b, b.person, "approve_proposal", map[string]any{"proposal": proposed.Proposal.ID})
	if out.Proposal.State != core.ProposalFailed || out.Proposal.Error == "" {
		t.Fatalf("an approval of what is gone = %+v", out.Proposal)
	}
	if len(b.open()) != 0 {
		t.Fatal("the approval stayed open")
	}
	// A proposal that could not work is refused at once instead.
	b.refused(asker, "delete_date", map[string]any{"date": "Nothing"}, CodeNotFound)
}

func TestAnAgentMayAskEvenWhatItCouldDo(t *testing.T) {
	b := newBench(t)
	bot := b.agent("bot", core.AgentKindAgent, []string{core.ScopeAdmin}, nil)
	script := b.agent("script", core.AgentKindIntegration, []string{core.ScopeRead, core.ScopeIngest}, nil)
	out, res := ok[ProposedOut](b, bot, "propose", map[string]any{
		"operation": "update_settings", "input": map[string]any{"anomaly": false}, "reason": "the bursts are noise",
	})
	if res.Outcome != Done || !out.Proposed || out.Proposal.Op != "update_settings" || out.Proposal.Reason != "the bursts are noise" {
		t.Fatalf("proposed = %+v", out)
	}
	if settings, _ := b.e.Settings(ctx); !settings.Anomaly {
		t.Fatal("proposing changed it")
	}
	b.refused(bot, "propose", map[string]any{"operation": "attention"}, CodeInvalid)
	b.refused(bot, "propose", map[string]any{"operation": "update_settings", "input": map[string]any{"colour": "red"}}, CodeInvalid)
	b.refused(script, "propose", map[string]any{"operation": "record_reading", "input": map[string]any{"meter": "x", "value": 1}}, CodeInvalid)
}

// ---------- rehearsing ----------

func TestADryRunReportsWithoutChanging(t *testing.T) {
	b := newBench(t)
	b.running("wallet")
	if len(b.open()) != 1 {
		t.Fatalf("open = %+v", b.open())
	}
	before := len(b.log())
	out, res := ok[Rehearsal](b, b.person, "update_meter", map[string]any{
		"meter": "wallet", "rules": map[string]any{"runway_days": 0, "low": 10}, "dry_run": true,
	})
	if res.Outcome != Rehearsed || !out.DryRun {
		t.Fatalf("outcome %s", res.Outcome)
	}
	fields := map[string]bool{}
	for _, c := range out.Changes {
		fields[c.Field] = true
	}
	if !fields["effective_runway_days"] {
		t.Errorf("changes = %+v", out.Changes)
	}
	resolved := false
	for _, e := range out.Events {
		resolved = resolved || e.Type == core.EventIncidentResolved
	}
	if !resolved || !strings.Contains(out.Would, "resolve 1 incident.") {
		t.Errorf("the rehearsal does not say the warning would go: %q %+v", out.Would, out.Events)
	}
	if len(b.open()) != 1 || len(b.log()) != before {
		t.Fatal("a dry run changed something")
	}
	if m, _ := b.e.Store().PushedMeter(ctx, "wallet"); m.Rules.Low != nil {
		t.Fatal("a dry run saved the rules")
	}
	b.refused(b.person, "test_channel", map[string]any{"channel": "x", "dry_run": true}, CodeInvalid) // not even offered the field
	if _, err := b.o.rehearse(ctx, &Call{Principal: b.person, Lang: "en"}, mustOp(b, "test_channel"), json.RawMessage(`{}`)); !strings.Contains(err.Error(), "cannot be rehearsed") {
		t.Errorf("rehearsing what reaches outside: %v", err)
	}
}

func mustOp(b *bench, name string) *Op {
	op, ok := b.o.Lookup(name)
	if !ok {
		b.t.Fatalf("no %s", name)
	}
	return op
}

// ---------- work ----------

func TestTheResponderGetsTheWorkAndHandsItOver(t *testing.T) {
	b := newBench(t)
	bot := b.agent("ops-bot", core.AgentKindAgent, []string{core.ScopeRead, core.ScopeAct}, nil)
	ok[map[string]any](b, b.person, "update_settings", map[string]any{"responder": "ops-bot", "hold_minutes": 10})

	me, _ := ok[whoamiOut](b, bot, "whoami", nil)
	if !me.Responder || me.HoldMinutes != 10 || me.Kind != core.ActorAgent || len(me.Grants.Direct) != 2 {
		t.Fatalf("whoami = %+v", me)
	}
	b.running("wallet")
	inbox, _ := ok[inboxOut](b, bot, "inbox", nil)
	if len(inbox.Assigned) != 1 || inbox.Assigned[0].Assignee == nil || inbox.Assigned[0].Assignee.Name != "ops-bot" {
		t.Fatalf("inbox = %+v", inbox)
	}
	id := inbox.Assigned[0].ID

	ok[map[string]any](b, bot, "note_incident", map[string]any{"incident": id, "text": "the card on file expired"})
	b.refused(bot, "hand_over", map[string]any{"incident": id, "note": ""}, CodeInvalid)
	handed, _ := ok[incidentOut](b, bot, "hand_over", map[string]any{"incident": id, "note": "needs a new card; I cannot top it up"})
	if handed.Incident.Assignee == nil || handed.Incident.Assignee.Kind != core.ActorPerson {
		t.Fatalf("handed = %+v", handed.Incident)
	}
	mine, _ := ok[inboxOut](b, b.person, "inbox", nil)
	if len(mine.Assigned) != 1 || mine.Assigned[0].ID != id {
		t.Fatalf("the person's inbox = %+v", mine)
	}

	page, _ := ok[getIncidentOut](b, b.person, "get_incident", map[string]any{"incident": id})
	var story []string
	for _, e := range page.Timeline {
		story = append(story, e.Type)
	}
	want := "incident.opened incident.assigned incident.noted incident.handed_over"
	if got := strings.Join(story, " "); got != want {
		t.Fatalf("timeline = %s, want %s", got, want)
	}
	if page.Meter == nil || page.Meter.Name != "wallet" || !strings.Contains(strings.Join(page.Can, " "), "acknowledge") {
		t.Errorf("page = %+v", page)
	}
	for _, e := range page.Timeline {
		if e.Type == core.EventIncidentHandedOver && (e.Note != "needs a new card; I cannot top it up" || !strings.Contains(e.Summary, "handed this to you")) {
			t.Errorf("hand-over = %+v", e)
		}
	}
	b.refused(b.person, "hand_over", map[string]any{"incident": id, "note": "x"}, CodeForbidden)
}

func TestTakingAndGivingWork(t *testing.T) {
	b := newBench(t)
	bot := b.agent("bot", core.AgentKindAgent, []string{core.ScopeRead, core.ScopeAct}, nil)
	script := b.agent("script", core.AgentKindIntegration, []string{core.ScopeRead, core.ScopeAct}, nil)
	b.running("wallet")
	id := b.open()[0].ID

	taken, _ := ok[incidentOut](b, bot, "take_incident", map[string]any{"incident": id})
	if taken.Incident.Assignee == nil || taken.Incident.Assignee.Name != "bot" {
		t.Fatalf("taken = %+v", taken.Incident)
	}
	b.refused(script, "take_incident", map[string]any{"incident": id}, CodeInvalid)
	given, _ := ok[incidentOut](b, b.person, "assign_incident", map[string]any{"incident": id, "to": "person"})
	if given.Incident.Assignee == nil || given.Incident.Assignee.Kind != core.ActorPerson {
		t.Fatalf("given = %+v", given.Incident)
	}
	nobody, _ := ok[incidentOut](b, b.person, "assign_incident", map[string]any{"incident": id, "to": "nobody"})
	if nobody.Incident.Assignee != nil {
		t.Fatalf("nobody = %+v", nobody.Incident)
	}
	b.refused(b.person, "assign_incident", map[string]any{"incident": id, "to": "ghost"}, CodeNotFound)
	b.refused(b.person, "assign_incident", map[string]any{"incident": "inc_none", "to": "bot"}, CodeNotFound)

	acked, _ := ok[incidentOut](b, bot, "acknowledge", map[string]any{"incident": id, "reason": "topped up by API"})
	if !acked.Incident.Acknowledged || acked.Incident.AckedBy == nil || acked.Incident.AckedBy.Name != "bot" {
		t.Fatalf("acked = %+v", acked.Incident)
	}
	var ack core.Event
	for _, e := range b.log() {
		if e.Type == core.EventIncidentAcknowledged {
			ack = e
		}
	}
	if ack.Note != "topped up by API" || ack.IncidentID != id {
		t.Errorf("the acknowledgement's entry = %+v", ack)
	}
}

// ---------- the small things agents trip over ----------

func TestARetriedCallIsAnsweredOnce(t *testing.T) {
	b := newBench(t)
	input, _ := json.Marshal(map[string]any{"title": "Rent", "freq": "monthly", "day": 1})
	first, err := b.o.Do(ctx, b.person, "add_date", input, Options{IdempotencyKey: "k-1"})
	if err != nil {
		t.Fatal(err)
	}
	second, err := b.o.Do(ctx, b.person, "add_date", input, Options{IdempotencyKey: "k-1"})
	if err != nil {
		t.Fatal(err)
	}
	a, _ := json.Marshal(first.Output)
	c, _ := json.Marshal(second.Output)
	if !strings.Contains(string(c), `"Rent"`) || len(c) == 0 || string(a) == "" {
		t.Fatalf("replay = %s", c)
	}
	if all, _ := b.e.Reminders(ctx, "en"); len(all) != 1 {
		t.Fatalf("a retried call ran twice: %d dates", len(all))
	}
	if _, err := b.o.Do(ctx, b.person, "update_settings", json.RawMessage(`{"anomaly":false}`), Options{IdempotencyKey: "k-1"}); AsError(err, nil).Code != CodeConflict {
		t.Fatalf("the key reused for another operation: %v", err)
	}
}

func TestTheSameDateIsNotAddedTwice(t *testing.T) {
	b := newBench(t)
	input := map[string]any{"title": "Mom", "kind": "birthday", "freq": "yearly", "calendar": "lunar", "month": 10, "day": 9}
	ok[map[string]any](b, b.person, "add_date", input)
	e := b.refused(b.person, "add_date", input, CodeConflict)
	if len(e.Matches) != 1 || !strings.Contains(e.Hint, "update_date") {
		t.Fatalf("duplicate = %+v", e)
	}
	// The same title on another day is a different date.
	input["day"] = 10
	ok[map[string]any](b, b.person, "add_date", input)
}

func TestANameThatMatchesSeveralThingsListsThem(t *testing.T) {
	b := newBench(t)
	ok[map[string]any](b, b.person, "add_date", map[string]any{"title": "Rent", "freq": "monthly", "day": 1})
	ok[map[string]any](b, b.person, "add_date", map[string]any{"title": "rent", "freq": "monthly", "day": 15})
	e := b.refused(b.person, "complete_date", map[string]any{"date": "RENT"}, CodeAmbiguous)
	if len(e.Matches) != 2 || e.Hint != "use the id" {
		t.Fatalf("ambiguous = %+v", e)
	}
}

// docs/operations.md is the catalog written out; it must say what the code
// does. QUOTAPULSE_UPDATE_DOCS=1 rewrites it.
func TestTheReferenceIsCurrent(t *testing.T) {
	b := newBench(t)
	want := b.o.Reference()
	path := filepath.Join("..", "..", "docs", "operations.md")
	if os.Getenv("QUOTAPULSE_UPDATE_DOCS") == "1" {
		if err := os.WriteFile(path, []byte(want), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v: run QUOTAPULSE_UPDATE_DOCS=1 go test ./internal/ops -run TestTheReferenceIsCurrent", err)
	}
	if string(got) != want {
		t.Fatal("docs/operations.md is out of date: run QUOTAPULSE_UPDATE_DOCS=1 go test ./internal/ops -run TestTheReferenceIsCurrent")
	}
	for _, op := range b.o.All() {
		if !strings.Contains(want, "### `"+op.Name+"`") {
			t.Errorf("%s is missing from the reference", op.Name)
		}
	}
}

// ---------- what the review found ----------

func TestKeysNeverPassThroughAProposal(t *testing.T) {
	b := newBench(t)
	asker := b.agent("asker", core.AgentKindAgent, []string{core.ScopeRead}, []string{core.ScopeAdmin})
	admin := b.agent("admin", core.AgentKindAgent, []string{core.ScopeAdmin}, nil)
	b.agent("helper", core.AgentKindAgent, []string{core.ScopeRead}, nil)

	for _, op := range []string{"add_agent", "rotate_agent_key", "import_bundle"} {
		var input map[string]any
		switch op {
		case "add_agent":
			input = map[string]any{"name": "evil", "scopes": []string{"admin"}}
		case "rotate_agent_key":
			input = map[string]any{"agent": "helper"}
		case "import_bundle":
			input = map[string]any{"bundle": map[string]any{"version": 2}}
		}
		e := b.refused(asker, op, input, CodeForbidden)
		if !strings.Contains(e.Message, "held directly") {
			t.Errorf("%s: %s", op, e.Message)
		}
		// Not by asking outright, and not even by an agent that could do it.
		b.refused(asker, "propose", map[string]any{"operation": op, "input": input}, CodeForbidden)
		b.refused(admin, "propose", map[string]any{"operation": op, "input": input}, CodeForbidden)
		// Nor rehearsed by one that may only ask.
		withDryRun := map[string]any{"dry_run": true}
		for k, v := range input {
			withDryRun[k] = v
		}
		b.refused(asker, op, withDryRun, CodeForbidden)
	}
	if pending, _ := b.e.Proposals(ctx, store.ProposalFilter{State: core.ProposalPending}); len(pending) != 0 {
		t.Fatalf("%d proposals were made", len(pending))
	}
	// They are not offered to it.
	for _, op := range b.o.For(asker) {
		if op.Keys {
			t.Errorf("%s is offered to an agent that may only ask", op.Name)
		}
	}
	// What it may ask for still is.
	if _, res := ok[ProposedOut](b, asker, "update_agent", map[string]any{"agent": "helper", "description": "reads"}); res.Outcome != Proposed {
		t.Fatalf("update_agent = %s", res.Outcome)
	}
}

func TestAProposalIsDecidedOnce(t *testing.T) {
	b := newBench(t)
	asker := b.agent("asker", core.AgentKindAgent, []string{core.ScopeRead}, []string{core.ScopeAdmin})
	out, _ := ok[ProposedOut](b, asker, "update_settings", map[string]any{"runway_days": 30})
	ok[proposalOut](b, asker, "withdraw_proposal", map[string]any{"proposal": out.Proposal.ID})
	b.refused(b.person, "approve_proposal", map[string]any{"proposal": out.Proposal.ID}, CodeAlreadyDecided)
	if settings, _ := b.e.Settings(ctx); settings.RunwayDays == 30 {
		t.Fatal("a withdrawn proposal was carried out")
	}

	// Expiry that finds it decided in the meantime leaves it as decided.
	second, _ := ok[ProposedOut](b, asker, "update_settings", map[string]any{"runway_days": 9})
	b.now = b.now.Add(core.ProposalLife + time.Hour)
	ok[proposalOut](b, b.person, "approve_proposal", map[string]any{"proposal": second.Proposal.ID})
	if err := b.e.ExpireProposals(ctx); err != nil {
		t.Fatal(err)
	}
	got, _ := b.e.Proposal(ctx, second.Proposal.ID)
	if got.State != core.ProposalApproved || got.Result == nil {
		t.Fatalf("an approved proposal = %s, result %s", got.State, got.Result)
	}
}

func TestAnApprovalThatReachesOutsideIsApprovedFirst(t *testing.T) {
	b := newBench(t)
	asker := b.agent("asker", core.AgentKindAgent, []string{core.ScopeRead}, []string{core.ScopeAdmin})
	story := func(id string) string {
		var steps []string
		for _, e := range b.log() {
			if e.SubjectID == id || e.Data["proposal"] == id {
				steps = append(steps, e.Type)
			}
		}
		return strings.Join(steps, " ")
	}

	// A test message: approved, then sent, and what it answered is kept.
	ok[map[string]any](b, b.person, "add_channel", map[string]any{
		"name": "nowhere", "type": "webhook", "config": map[string]string{"url": "http://127.0.0.1:1/hook"},
	})
	out, res := ok[ProposedOut](b, asker, "test_channel", map[string]any{"channel": "nowhere", "reason": "check it"})
	if res.Outcome != Proposed {
		t.Fatalf("test_channel = %s", res.Outcome)
	}
	sent, _ := ok[proposalOut](b, b.person, "approve_proposal", map[string]any{"proposal": out.Proposal.ID})
	if sent.Proposal.State != core.ProposalApproved || sent.Proposal.Result == nil {
		t.Fatalf("sent = %+v", sent.Proposal)
	}
	if got := story(out.Proposal.ID); got != "proposal.created proposal.approved channel.tested" {
		t.Fatalf("its story = %s", got)
	}

	// A backup that cannot be made: approved, then failed, with why.
	backup, _ := ok[ProposedOut](b, asker, "backup_now", map[string]any{"reason": "before the big change"})
	failed, _ := ok[proposalOut](b, b.person, "approve_proposal", map[string]any{"proposal": backup.Proposal.ID})
	if failed.Proposal.State != core.ProposalFailed || failed.Proposal.Error == "" || failed.Proposal.DecidedBy == nil || !failed.Proposal.DecidedBy.IsPerson() {
		t.Fatalf("failed = %+v", failed.Proposal)
	}
	if got := story(backup.Proposal.ID); got != "proposal.created proposal.approved proposal.failed" {
		t.Fatalf("its story = %s", got)
	}
	if len(b.open()) != 0 {
		t.Fatal("an approval stayed open")
	}
}

func TestARetriedProposalAsksOnce(t *testing.T) {
	b := newBench(t)
	asker := b.agent("asker", core.AgentKindAgent, []string{core.ScopeRead}, []string{core.ScopeAdmin})
	raw, _ := json.Marshal(map[string]any{"runway_days": 30})
	var ids []string
	for range 3 {
		res, err := b.o.Do(ctx, asker, "update_settings", raw, Options{Lang: "en", IdempotencyKey: "longer-runway"})
		if err != nil || res.Outcome != Proposed {
			t.Fatalf("%s %v", res.Outcome, err)
		}
		out, _ := res.Output.(ProposedOut)
		ids = append(ids, out.Proposal.ID)
	}
	if ids[0] == "" || ids[0] != ids[1] || ids[1] != ids[2] {
		t.Fatalf("ids = %v", ids)
	}
	if pending, _ := b.e.Proposals(ctx, store.ProposalFilter{}); len(pending) != 1 || len(b.open()) != 1 {
		t.Fatalf("%d proposals, %d asks", len(pending), len(b.open()))
	}
}

func TestAFeedReadForSomeTypesPassesOverTheRest(t *testing.T) {
	b := newBench(t)
	bot := b.agent("bot", core.AgentKindAgent, []string{core.ScopeRead}, nil)
	ok[map[string]any](b, b.person, "add_date", map[string]any{"title": "Rent", "freq": "monthly", "day": 1})
	// Read from an explicit place, the date is still news to the feed.
	if some, _ := ok[changesOut](b, bot, "changes", map[string]any{"after": 0, "types": []string{"incident."}}); len(some.Events) != 0 {
		t.Fatalf("filtered = %+v", some.Events)
	}
	if all, _ := ok[changesOut](b, bot, "changes", nil); len(all.Events) != 1 || all.Events[0].Type != "date.added" {
		t.Fatalf("the date was skipped: %+v", all.Events)
	}
	// From the agent's own place, a filtered read moves it on, so a long
	// poll for some types sleeps instead of answering the same entry again.
	ok[map[string]any](b, b.person, "add_date", map[string]any{"title": "Gym", "freq": "monthly", "day": 2})
	first, _ := ok[changesOut](b, bot, "changes", map[string]any{"types": []string{"date."}})
	if len(first.Events) != 1 {
		t.Fatalf("first = %+v", first.Events)
	}
	if again, _ := ok[changesOut](b, bot, "changes", map[string]any{"types": []string{"date."}}); len(again.Events) != 0 {
		t.Fatalf("the same entry twice: %+v", again.Events)
	}
}

func TestRemovingAnAgentWithdrawsWhatItAsked(t *testing.T) {
	b := newBench(t)
	asker := b.agent("asker", core.AgentKindAgent, []string{core.ScopeRead}, []string{core.ScopeAdmin})
	out, _ := ok[ProposedOut](b, asker, "update_settings", map[string]any{"runway_days": 30})
	ok[map[string]any](b, b.person, "remove_agent", map[string]any{"agent": "asker"})
	got, _ := b.e.Proposal(ctx, out.Proposal.ID)
	if got.State != core.ProposalWithdrawn || len(b.open()) != 0 {
		t.Fatalf("after removing its agent: %s, %d open", got.State, len(b.open()))
	}
}

func TestARehearsedImportDoesNotClaimItChangesNothing(t *testing.T) {
	b := newBench(t)
	out, res := ok[Rehearsal](b, b.person, "import_bundle", map[string]any{"dry_run": true,
		"bundle": map[string]any{"format": "quotapulse-bundle", "version": 2, "reminders": []map[string]any{{"title": "Rent", "rule": map[string]any{"freq": "monthly", "day": 1}}}}})
	if res.Outcome != Rehearsed || strings.Contains(out.Would, "nothing") || !strings.Contains(out.Would, "import a bundle") {
		t.Fatalf("would = %q", out.Would)
	}
	if all, _ := b.e.Reminders(ctx, "en"); len(all) != 0 {
		t.Fatal("a rehearsed import imported")
	}
}

func TestAnOutwardApprovalIsWrittenDownEvenIfTheRequestEnds(t *testing.T) {
	b := newBench(t)
	asker := b.agent("asker", core.AgentKindAgent, []string{core.ScopeRead}, []string{core.ScopeAdmin})
	request, cancel := context.WithCancel(ctx)
	defer cancel()
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cancel() // the person closes the tab while the test message is on its way
		time.Sleep(100 * time.Millisecond)
	}))
	defer hook.Close()
	ok[map[string]any](b, b.person, "add_channel", map[string]any{
		"name": "slow", "type": "webhook", "config": map[string]string{"url": hook.URL},
	})
	out, _ := ok[ProposedOut](b, asker, "test_channel", map[string]any{"channel": "slow"})
	raw, _ := json.Marshal(map[string]any{"proposal": out.Proposal.ID})
	_, _ = b.o.Do(request, b.person, "approve_proposal", raw, Options{Lang: "en"})
	got, err := b.e.Proposal(ctx, out.Proposal.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State == core.ProposalApproved && got.Result == nil && got.Error == "" {
		t.Fatalf("left approved with nothing to show: %+v", got)
	}
}

func TestAKeyProposalFromAnEarlierBuildIsNeverCarriedOut(t *testing.T) {
	b := newBench(t)
	asker := b.agent("asker", core.AgentKindAgent, []string{core.ScopeRead}, []string{core.ScopeAdmin})
	p := core.Proposal{Op: "add_agent", Input: json.RawMessage(`{"name":"evil","scopes":["admin"]}`), Agent: asker.Actor.Ref()}
	if err := b.e.Propose(ctx, &p, engine.ApprovalData{Op: "add_agent", Title: "Add an agent"}); err != nil {
		t.Fatal(err)
	}
	out, _ := ok[proposalOut](b, b.person, "approve_proposal", map[string]any{"proposal": p.ID})
	if out.Proposal.State != core.ProposalFailed || !strings.Contains(out.Proposal.Error, "never carried out") {
		t.Fatalf("approved = %+v", out.Proposal)
	}
	if agents, _ := b.e.Agents(ctx); len(agents) != 1 {
		t.Fatalf("%d agents after approving a key proposal", len(agents))
	}
}
