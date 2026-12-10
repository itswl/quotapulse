package ops

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/itswl/quotapulse/internal/core"
	"github.com/itswl/quotapulse/internal/engine"
	"github.com/itswl/quotapulse/internal/provider"
	"github.com/itswl/quotapulse/internal/secret"
	"github.com/itswl/quotapulse/internal/store"
)

// These tests call the operations the dashboard and MCP share but which the
// bench-wide tests exercised only through other doors (or not at all): the
// account, agent and reading handlers, and the date lifecycle edges.

type accountJSON struct {
	ID         string            `json:"id"`
	Name       string            `json:"name"`
	Provider   string            `json:"provider"`
	Enabled    bool              `json:"enabled"`
	Credential map[string]string `json:"credential"`
}

func TestAccountsThroughTheCatalog(t *testing.T) {
	b := newBench(t)

	listed, _ := ok[struct {
		Accounts []accountJSON `json:"accounts"`
	}](b, b.person, "list_accounts", map[string]any{})
	if len(listed.Accounts) != 0 {
		t.Fatalf("a fresh bench lists %d accounts", len(listed.Accounts))
	}

	created, _ := ok[struct {
		Account accountJSON `json:"account"`
	}](b, b.person, "add_account", map[string]any{
		"name": "Main", "provider": "deepseek",
		"credential": map[string]string{"api_key": "sk-coverage-secret-0001"},
	})
	if created.Account.Name != "Main" || created.Account.Credential["api_key"] == "sk-coverage-secret-0001" {
		t.Fatalf("created = %+v (the secret must be masked)", created.Account)
	}

	// Listing filters by query over name, provider and group.
	filtered, _ := ok[struct {
		Accounts []accountJSON `json:"accounts"`
	}](b, b.person, "list_accounts", map[string]any{"query": "deepseek"})
	if len(filtered.Accounts) != 1 {
		t.Fatalf("query deepseek matched %d accounts", len(filtered.Accounts))
	}
	none, _ := ok[struct {
		Accounts []accountJSON `json:"accounts"`
	}](b, b.person, "list_accounts", map[string]any{"query": "nope-nope"})
	if len(none.Accounts) != 0 {
		t.Fatalf("query nope-nope matched %d accounts", len(none.Accounts))
	}

	disabled := false
	updated, _ := ok[struct {
		Account accountJSON `json:"account"`
	}](b, b.person, "update_account", map[string]any{
		"account": "Main", "name": "Main Renamed", "enabled": disabled,
	})
	if updated.Account.Name != "Main Renamed" || updated.Account.Enabled {
		t.Fatalf("updated = %+v", updated.Account)
	}

	// By name, by id, and not at all.
	b.refused(b.person, "update_account", map[string]any{"account": "ghost"}, CodeNotFound)
	if _, err := b.do(b.person, "delete_account", map[string]any{"account": created.Account.ID}); err != nil {
		t.Fatalf("delete by id: %v", err)
	}
	listed, _ = ok[struct {
		Accounts []accountJSON `json:"accounts"`
	}](b, b.person, "list_accounts", map[string]any{})
	if len(listed.Accounts) != 0 {
		t.Fatalf("deleted account still listed: %d", len(listed.Accounts))
	}
}

func TestTestAccountWithAnUnsavedDefinition(t *testing.T) {
	b := newBench(t)
	// Point a throwaway bench at a loopback platform instead: rebuild its
	// engine on the same store is overkill — the definition-less branch and
	// the unknown-provider branch are what must not panic here.
	b.refused(b.person, "test_account", map[string]any{}, CodeInvalid)
	if _, err := b.do(b.person, "test_account", map[string]any{
		"provider": "no-such-provider", "credential": map[string]string{"api_key": "x"},
	}); err == nil {
		t.Fatal("an unknown provider tested clean")
	}
}

func TestTestAccountAgainstASavedDefinitionOnLoopback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"balance": 7}`))
	}))
	defer srv.Close()

	st, err := store.Open(filepath.Join(t.TempDir(), "quotapulse.db"), secret.FromPassphrase("test"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	now := time.Date(2026, 11, 16, 2, 0, 0, 0, time.UTC)
	e := engine.New(engine.Options{Store: st, Log: quiet, Now: func() time.Time { return now },
		Fetcher: provider.NewClientAllowPrivate(true)})
	b := &bench{t: t, e: e, now: now, person: Person(core.ViaDashboard)}
	b.o = New(e, quiet)

	definition := map[string]any{
		"id": "cov-platform", "name": "Cov",
		"fields":  []any{map[string]any{"key": "api_key", "label": "API Key", "secret": true}},
		"request": map[string]any{"url": srv.URL + "/balance", "auth": map[string]any{"type": "bearer"}},
		"extract": "{value: .balance}",
	}
	result, _ := ok[struct {
		OK      bool `json:"ok"`
		Samples []struct {
			Value float64 `json:"value"`
		} `json:"samples"`
	}](b, b.person, "test_account", map[string]any{
		"definition": definition,
		"credential": map[string]string{"api_key": "sk-test-0001"},
	})
	if !result.OK || len(result.Samples) != 1 || result.Samples[0].Value != 7 {
		t.Fatalf("test_account = %+v", result)
	}
}

func TestRecordReadingsThroughTheCatalog(t *testing.T) {
	b := newBench(t)

	one, _ := ok[struct {
		Meter struct {
			Key   string  `json:"key"`
			Value float64 `json:"value"`
		} `json:"meter"`
	}](b, b.person, "record_reading", map[string]any{
		"meter": "local-tool", "kind": "counter", "unit": "calls", "value": 42,
	})
	if one.Meter.Key != "local-tool" || one.Meter.Value != 42 {
		t.Fatalf("record_reading = %+v", one.Meter)
	}
	// The kind is only needed the first time.
	if _, err := b.do(b.person, "record_reading", map[string]any{"meter": "local-tool", "value": 43}); err != nil {
		t.Fatalf("second reading: %v", err)
	}
	// A malformed timestamp is refused before anything is stored.
	b.refused(b.person, "record_reading", map[string]any{"meter": "x", "kind": "balance", "value": 1, "at": "whenever"}, CodeInvalid)

	batch, _ := ok[struct {
		Accepted int `json:"accepted"`
		Meters   []struct {
			Key string `json:"key"`
		} `json:"meters"`
	}](b, b.person, "record_readings", map[string]any{"readings": []any{
		map[string]any{"meter": "batch-a", "kind": "balance", "value": 10},
		map[string]any{"meter": "batch-b", "kind": "balance", "value": 20},
	}})
	if batch.Accepted != 2 || len(batch.Meters) != 2 {
		t.Fatalf("record_readings = %+v", batch)
	}
	b.refused(b.person, "record_readings", map[string]any{"readings": []any{}}, CodeInvalid)
	many := make([]any, 501)
	for i := range many {
		many[i] = map[string]any{"meter": fmt.Sprintf("m%d", i), "kind": "balance", "value": 1}
	}
	b.refused(b.person, "record_readings", map[string]any{"readings": many}, CodeInvalid)
}

func TestSampleNowThroughTheCatalog(t *testing.T) {
	b := newBench(t)
	ok[struct {
		Account accountJSON `json:"account"`
	}](b, b.person, "add_account", map[string]any{
		"name": "Sampler", "provider": "deepseek",
		"credential": map[string]string{"api_key": "k"},
	})
	out, _ := ok[struct {
		Requested string `json:"requested"`
	}](b, b.person, "sample_now", map[string]any{"account": "Sampler"})
	if out.Requested != "Sampler" {
		t.Fatalf("sample_now requested %q", out.Requested)
	}
	out, _ = ok[struct {
		Requested string `json:"requested"`
	}](b, b.person, "sample_now", map[string]any{})
	if out.Requested != "every account" {
		t.Fatalf("sample_now (all) requested %q", out.Requested)
	}
	b.refused(b.person, "sample_now", map[string]any{"account": "ghost"}, CodeNotFound)
}

type agentJSON struct {
	Name      string     `json:"name"`
	Prefix    string     `json:"prefix"`
	ExpiresAt *time.Time `json:"expires_at"`
}

func TestAgentsThroughTheCatalog(t *testing.T) {
	b := newBench(t)
	expires := b.now.Add(48 * time.Hour).Format(time.RFC3339)
	created, _ := ok[struct {
		Agent   agentJSON `json:"agent"`
		Key     string    `json:"key"`
		Connect struct {
			URL string         `json:"url"`
			MCP map[string]any `json:"mcp"`
		} `json:"connect"`
	}](b, b.person, "add_agent", map[string]any{
		"name": "coverage-bot", "scopes": []string{"read"}, "expires_at": expires,
	})
	if !strings.HasPrefix(created.Key, "qp_") || created.Agent.ExpiresAt == nil {
		t.Fatalf("add_agent = %+v", created.Agent)
	}
	if !strings.HasSuffix(created.Connect.URL, "/api/v1/ops") {
		t.Fatalf("connect url = %q", created.Connect.URL)
	}
	rawConnect, _ := json.Marshal(created.Connect.MCP)
	if !strings.Contains(string(rawConnect), created.Key) {
		t.Fatal("the MCP connect block does not carry the new key")
	}

	// Listing never carries a key.
	res, err := b.do(b.person, "list_agents", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	rawList, _ := json.Marshal(res.Output)
	if strings.Contains(string(rawList), created.Key) {
		t.Fatal("list_agents leaked a key")
	}
	if !strings.Contains(string(rawList), "coverage-bot") {
		t.Fatalf("list_agents = %s", rawList)
	}

	rotated, _ := ok[struct {
		Key string `json:"key"`
	}](b, b.person, "rotate_agent_key", map[string]any{"agent": "coverage-bot"})
	if rotated.Key == created.Key || !strings.HasPrefix(rotated.Key, "qp_") {
		t.Fatal("rotation did not mint a fresh key")
	}

	// An agent cannot remove itself; the person can remove it.
	self := b.agent("self-remover", "agent", []string{"admin"}, nil)
	b.refused(self, "remove_agent", map[string]any{"agent": "self-remover"}, CodeInvalid)
	if out, _ := ok[struct {
		Removed bool `json:"removed"`
	}](b, self, "remove_agent", map[string]any{"agent": "coverage-bot"}); !out.Removed {
		t.Fatal("the person-side removal was not carried out")
	}

	b.refused(b.person, "add_agent", map[string]any{"name": "bad-expiry", "expires_at": "soon"}, CodeInvalid)
}

func TestDateLifecycleEdges(t *testing.T) {
	b := newBench(t)
	added, _ := ok[struct {
		Date struct{ ID string } `json:"date"`
	}](b, b.person, "add_date", map[string]any{"title": "Coverage Day", "freq": "monthly", "day": 3})
	id := added.Date.ID

	snoozed, _ := ok[struct {
		Date struct{ ID string } `json:"date"`
	}](b, b.person, "snooze_date", map[string]any{"date": id, "until": "2026-12-05"})
	if snoozed.Date.ID != id {
		t.Fatalf("snoozed = %+v", snoozed.Date)
	}
	b.refused(b.person, "snooze_date", map[string]any{"date": id, "until": "bogus"}, CodeInvalid)
	ok[map[string]any](b, b.person, "unsnooze_date", map[string]any{"date": id})

	ok[map[string]any](b, b.person, "complete_date", map[string]any{"date": id})
	ok[map[string]any](b, b.person, "reopen_date", map[string]any{"date": id})
	b.refused(b.person, "reopen_date", map[string]any{"date": "ghost"}, CodeNotFound)

	ok[map[string]any](b, b.person, "update_date", map[string]any{"date": id, "notes": "coverage"})
	b.refused(b.person, "update_date", map[string]any{"date": id}, CodeInvalid)
}

func TestBackupNowWithoutARunner(t *testing.T) {
	b := newBench(t)
	// The bench wires no runtime runner, so the operation refuses cleanly
	// instead of panicking on a nil dependency.
	err := b.refused(b.person, "backup_now", map[string]any{}, CodeInvalid)
	if !strings.Contains(err.Message, "not available") {
		t.Fatalf("backup_now message = %q", err.Message)
	}
}
