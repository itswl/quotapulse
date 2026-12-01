package store

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/itswl/quotapulse/internal/core"
	"github.com/itswl/quotapulse/internal/secret"
)

// A 1.x database, as it is on disk, comes through the move to agents with
// every key still working, its history in the log, and every agent reading
// the log from the present.
func TestAVersion1DatabaseMovesToAgents(t *testing.T) {
	path := filepath.Join(t.TempDir(), "quotapulse.db")
	v1, err := migrations.ReadFile("migrations/0001_init.sql")
	must(t, err)
	db, err := sql.Open("sqlite", "file:"+path)
	must(t, err)
	_, err = db.Exec(string(v1))
	must(t, err)
	_, err = db.Exec("PRAGMA user_version = 1")
	must(t, err)

	at := func(d time.Duration) int64 { return t0.Add(d).Unix() }
	for _, stmt := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO tokens (id, name, hash, prefix, scopes, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
			[]any{"tok_agent0000001", "coding-agent", secret.HashToken("qp_agent"), "qp_age…", `["read","act"]`, at(0)}},
		{`INSERT INTO tokens (id, name, hash, prefix, scopes, last_used_at, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			[]any{"tok_report000001", "reporter", secret.HashToken("qp_report"), "qp_rep…", `["ingest"]`, at(time.Hour), at(0)}},
		{`INSERT INTO incidents (id, subject_type, subject_id, kind, severity, state, reason, title, data, opened_at, updated_at, resolved_at, acked_at)
			VALUES ('inc_old', 'meter', 'mtr_a', 'level', 'warning', 'resolved', 'runway', 'DeepSeek', '{"value":12}', ?, ?, ?, ?)`,
			[]any{at(time.Hour), at(3 * time.Hour), at(3 * time.Hour), at(2 * time.Hour)}},
		{`INSERT INTO incidents (id, subject_type, subject_id, kind, severity, state, reason, title, data, opened_at, updated_at)
			VALUES ('inc_now', 'account', 'acc_a', 'failing', 'critical', 'open', '', 'OpenRouter', '{}', ?, ?)`,
			[]any{at(2 * time.Hour), at(2 * time.Hour)}},
		{`INSERT INTO channels (id, name, type, config, topics, created_at, updated_at) VALUES ('chn_a', 'Phone', 'ntfy', x'00', '["meters"]', ?, ?)`,
			[]any{at(0), at(0)}},
	} {
		_, err := db.Exec(stmt.sql, stmt.args...)
		must(t, err)
	}
	must(t, db.Close())

	s, err := Open(path, secret.FromPassphrase("test"))
	must(t, err)
	defer s.Close()

	var version int
	must(t, s.db.QueryRow("PRAGMA user_version").Scan(&version))
	if version != 2 {
		t.Fatalf("schema version %d", version)
	}

	// Every key still works, under an agent of its own.
	agent, ok := s.Authenticate(ctx, "qp_agent", t0)
	if !ok || agent.ID != "agt_agent0000001" || agent.Kind != core.AgentKindAgent || !agent.Enabled ||
		!agent.Allows(core.ScopeAct) || len(agent.Propose) != 0 || !agent.UpdatedAt.Equal(t0) {
		t.Fatalf("agent = %+v, %v", agent, ok)
	}
	reporter, ok := s.Authenticate(ctx, "qp_report", t0.Add(2*time.Hour))
	if !ok || reporter.Kind != core.AgentKindIntegration || reporter.LastSeenAt == nil {
		t.Fatalf("a token that only reports is an integration: %+v, %v", reporter, ok)
	}

	// The log starts with the history: opened, resolved, in order.
	events, err := s.Events(ctx, EventFilter{Forward: true, Limit: 10})
	must(t, err)
	want := []struct{ typ, incident string }{
		{core.EventIncidentOpened, "inc_old"}, {core.EventIncidentOpened, "inc_now"}, {core.EventIncidentResolved, "inc_old"},
	}
	if len(events) != len(want) {
		t.Fatalf("events = %+v", events)
	}
	for i, w := range want {
		e := events[i]
		if e.Type != w.typ || e.IncidentID != w.incident || e.Actor.Kind != core.ActorSystem {
			t.Errorf("event %d = %+v, want %s %s", i, e, w.typ, w.incident)
		}
	}
	if events[0].Data["kind"] != "level" || events[0].Data["facts"].(map[string]any)["value"] != float64(12) || events[0].SubjectName != "DeepSeek" {
		t.Errorf("the history keeps what the incident said: %+v", events[0])
	}

	// An agent already here reads the log from the present on, not the
	// whole history as news.
	last, err := s.LastEventID(ctx)
	must(t, err)
	if agent.Cursor != last || reporter.Cursor != last {
		t.Errorf("cursors %d and %d, want %d", agent.Cursor, reporter.Cursor, last)
	}

	// The new columns read as nobody and nothing.
	inc, err := s.Incident(ctx, "inc_now")
	must(t, err)
	if inc.Assignee != nil || inc.AckedBy != nil || inc.AssignedAt != nil {
		t.Errorf("incident = %+v", inc)
	}
	ch, err := s.Channel(ctx, "chn_a")
	must(t, err)
	if ch.AgentID != "" || ch.ForAgent() {
		t.Errorf("channel = %+v", ch)
	}
}
