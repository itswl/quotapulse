package store

import (
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/itswl/quotapulse/internal/core"
	"github.com/itswl/quotapulse/internal/provider"
	"github.com/itswl/quotapulse/internal/recur"
)

// damage puts a value of the wrong kind into a row, as a damaged file or a
// hand-edited database would: the row is there and cannot be read back.
func damage(t *testing.T, s *Store, query string, args ...any) {
	t.Helper()
	if _, err := s.db.ExecContext(ctx, query, args...); err != nil {
		t.Fatal(err)
	}
}

// A closed database must fail every call. "Nothing there" would read as an
// empty install to whatever still holds the handle.
func TestAClosedDatabaseFailsEveryCallInsteadOfLookingEmpty(t *testing.T) {
	s := open(t)
	must(t, s.Close())
	a := core.Account{Credential: map[string]string{}}
	c := core.Channel{Config: map[string]string{}}
	var m core.Meter
	var r core.Reminder
	var agent core.Agent
	var d core.Delivery
	var secrets map[string]string
	def := provider.Definition{ID: "relay"}
	for _, call := range []struct {
		name string
		run  func() error
	}{
		{"Accounts", func() error { _, err := s.Accounts(ctx); return err }},
		{"Account", func() error { _, err := s.Account(ctx, "acc_x"); return err }},
		{"AccountByName", func() error { _, err := s.AccountByName(ctx, "A"); return err }},
		{"CreateAccount", func() error { return s.CreateAccount(ctx, &a, t0) }},
		{"UpdateAccount", func() error { return s.UpdateAccount(ctx, a, t0) }},
		{"DeleteAccount", func() error { return s.DeleteAccount(ctx, "acc_x") }},
		{"DueAccounts", func() error { _, err := s.DueAccounts(ctx, t0); return err }},
		{"ScheduleAccount", func() error { return s.ScheduleAccount(ctx, "acc_x", t0) }},
		{"SaveOutcome", func() error { _, err := s.SaveOutcome(ctx, "acc_x", Outcome{At: t0, NextAt: t0}); return err }},
		{"Meters", func() error { _, err := s.Meters(ctx); return err }},
		{"MetersOf", func() error { _, err := s.MetersOf(ctx, "acc_x"); return err }},
		{"Meter", func() error { _, err := s.Meter(ctx, "mtr_x"); return err }},
		{"PushedMeter", func() error { _, err := s.PushedMeter(ctx, "key"); return err }},
		{"MeterByKey", func() error { _, err := s.MeterByKey(ctx, "acc_x", "key"); return err }},
		{"CreateMeter", func() error { return s.CreateMeter(ctx, &m, t0) }},
		{"UpdateMeter", func() error { return s.UpdateMeter(ctx, m, t0) }},
		{"DeleteMeter", func() error { return s.DeleteMeter(ctx, "mtr_x") }},
		{"Record", func() error { return s.Record(ctx, &m, core.Reading{At: t0, Value: 1}, nil) }},
		{"ImportReadings", func() error { return s.ImportReadings(ctx, &m, nil) }},
		{"Readings", func() error { _, err := s.Readings(ctx, "mtr_x", t0); return err }},
		{"ReadingsBetween", func() error { _, err := s.ReadingsBetween(ctx, "mtr_x", t0, t0); return err }},
		{"ReadingCount", func() error { _, err := s.ReadingCount(ctx, "mtr_x"); return err }},
		{"Reminders", func() error { _, err := s.Reminders(ctx); return err }},
		{"Reminder", func() error { _, err := s.Reminder(ctx, "rem_x"); return err }},
		{"CreateReminder", func() error { return s.CreateReminder(ctx, &r, t0) }},
		{"UpdateReminder", func() error { return s.UpdateReminder(ctx, r, t0) }},
		{"DeleteReminder", func() error { return s.DeleteReminder(ctx, "rem_x") }},
		{"OpenIncidents", func() error { _, err := s.OpenIncidents(ctx); return err }},
		{"OpenIncidentsOf", func() error { _, err := s.OpenIncidentsOf(ctx, core.SubjectMeter, "mtr_x"); return err }},
		{"Incident", func() error { _, err := s.Incident(ctx, "inc_x"); return err }},
		{"Incidents", func() error { _, err := s.Incidents(ctx, IncidentFilter{}); return err }},
		{"SaveIncident", func() error { return s.SaveIncident(ctx, incident("inc_x", "mtr_x", core.IncidentLevel, "", t0)) }},
		{"Channels", func() error { _, err := s.Channels(ctx); return err }},
		{"Channel", func() error { _, err := s.Channel(ctx, "chn_x"); return err }},
		{"CreateChannel", func() error { return s.CreateChannel(ctx, &c, t0) }},
		{"UpdateChannel", func() error { return s.UpdateChannel(ctx, c, t0) }},
		{"DeleteChannel", func() error { return s.DeleteChannel(ctx, "chn_x") }},
		{"DueDeliveries", func() error { _, err := s.DueDeliveries(ctx, t0, 10); return err }},
		{"SaveDelivery", func() error { return s.SaveDelivery(ctx, d) }},
		{"Delivery", func() error { _, err := s.Delivery(ctx, 1); return err }},
		{"Deliveries", func() error { _, err := s.Deliveries(ctx, DeliveryFilter{}); return err }},
		{"DropPendingFor", func() error { _, err := s.DropPendingFor(ctx, "inc_x", ""); return err }},
		{"ChannelsHealth", func() error { _, err := s.ChannelsHealth(ctx); return err }},
		{"Enqueue", func() error { return s.Enqueue(ctx, &d) }},
		{"Agents", func() error { _, err := s.Agents(ctx); return err }},
		{"Agent", func() error { _, err := s.Agent(ctx, "agt_x"); return err }},
		{"CreateAgent", func() error { _, err := s.CreateAgent(ctx, &agent, t0); return err }},
		{"ImportAgent", func() error { return s.ImportAgent(ctx, &agent, "qp_x", t0) }},
		{"RestoreAgent", func() error { return s.RestoreAgent(ctx, &agent, "hash", "qp_x…", t0) }},
		{"UpdateAgent", func() error { return s.UpdateAgent(ctx, agent, t0) }},
		{"RotateKey", func() error { _, _, err := s.RotateKey(ctx, "agt_x", t0); return err }},
		{"SetCursor", func() error { return s.SetCursor(ctx, "agt_x", 1) }},
		{"AgentHashes", func() error { _, err := s.AgentHashes(ctx); return err }},
		{"DeleteAgent", func() error { return s.DeleteAgent(ctx, "agt_x") }},
		{"AddEvent", func() error { return s.AddEvent(ctx, &core.Event{Type: "x"}, t0) }},
		{"Events", func() error { _, err := s.Events(ctx, EventFilter{}); return err }},
		{"LastEventID", func() error { _, err := s.LastEventID(ctx); return err }},
		{"SaveProposal", func() error { return s.SaveProposal(ctx, &core.Proposal{}) }},
		{"Proposal", func() error { _, err := s.Proposal(ctx, "prp_x"); return err }},
		{"Proposals", func() error { _, err := s.Proposals(ctx, ProposalFilter{}); return err }},
		{"DropHeldFor", func() error { _, err := s.DropHeldFor(ctx, "inc_x", "agt_x", "x"); return err }},
		{"OpenIncidentsAssignedTo", func() error { _, err := s.OpenIncidentsAssignedTo(ctx, core.Owner("")); return err }},
		{"CustomProviders", func() error { _, err := s.CustomProviders(ctx); return err }},
		{"CustomProvider", func() error { _, err := s.CustomProvider(ctx, "relay"); return err }},
		{"SaveProvider", func() error { return s.SaveProvider(ctx, def, t0) }},
		{"DeleteProvider", func() error { return s.DeleteProvider(ctx, "relay") }},
		{"ProviderInUse", func() error { _, err := s.ProviderInUse(ctx, "relay"); return err }},
		{"Prune", func() error { _, err := s.Prune(ctx, t0); return err }},
		{"Backup", func() error { return s.Backup(ctx, filepath.Join(t.TempDir(), "backup.db")) }},
		{"Stats", func() error { _, err := s.Stats(ctx); return err }},
		{"Empty", func() error { _, err := s.Empty(ctx); return err }},
		{"State", func() error { _, _, err := s.State(ctx, "key"); return err }},
		{"SetState", func() error { return s.SetState(ctx, "key", "value") }},
		{"Secret", func() error { _, err := s.Secret(ctx, "key", &secrets); return err }},
		{"SetSecret", func() error { return s.SetSecret(ctx, "key", map[string]string{}) }},
		{"Settings", func() error { _, err := s.Settings(ctx); return err }},
		{"SaveSettings", func() error { return s.SaveSettings(ctx, core.DefaultSettings()) }},
		{"PasswordVerifier", func() error { _, err := s.PasswordVerifier(ctx); return err }},
		{"SetPasswordVerifier", func() error { return s.SetPasswordVerifier(ctx, []byte("v")) }},
		{"ForgetPassword", func() error { return s.ForgetPassword(ctx) }},
		{"SetSetupCode", func() error { return s.SetSetupCode(ctx, SetupCode{Hash: "h", Expires: t0}) }},
		{"SetupCode", func() error { _, _, err := s.SetupCode(ctx); return err }},
		{"migrate", func() error { return s.migrate(ctx) }},
		{"tx", func() error { return s.tx(ctx, func(*sql.Tx) error { return nil }) }},
	} {
		if err := call.run(); err == nil {
			t.Errorf("%s on a closed database returned no error", call.name)
		}
	}
	if _, ok := s.Authenticate(ctx, "qp_x", t0); ok {
		t.Error("a token authenticated against a closed database")
	}
}

// A row that cannot be read must fail the list. Ending it early would show
// an install with less in it than it has.
func TestARowThatCannotBeReadFailsTheListRatherThanTruncatingIt(t *testing.T) {
	s := open(t)
	newAccount(t, s, "A")
	b := newAccount(t, s, "B")
	damage(t, s, "UPDATE accounts SET interval_s = 'abc' WHERE id = ?", b.ID)
	if _, err := s.Accounts(ctx); err == nil {
		t.Error("Accounts ended at a row that does not scan")
	}
	if _, err := s.DueAccounts(ctx, t0); err == nil {
		t.Error("DueAccounts ended at a row that does not scan")
	}
	if _, err := s.Account(ctx, b.ID); err == nil || errors.Is(err, ErrNotFound) {
		t.Errorf("Account on a damaged row: %v", err)
	}

	chn := core.Channel{Name: "Feishu", Type: "feishu", Config: map[string]string{}}
	must(t, s.CreateChannel(ctx, &chn, t0))
	damage(t, s, "UPDATE channels SET created_at = 'abc'")
	if _, err := s.Channels(ctx); err == nil {
		t.Error("Channels ended at a row that does not scan")
	}
	if _, err := s.Channel(ctx, chn.ID); err == nil {
		t.Error("Channel on a damaged row returned no error")
	}

	m := pushed(t, s, "damaged")
	damage(t, s, "UPDATE meters SET sort = 'abc'")
	if _, err := s.Meters(ctx); err == nil {
		t.Error("Meters ended at a row that does not scan")
	}
	if _, err := s.Meter(ctx, m.ID); err == nil {
		t.Error("Meter on a damaged row returned no error")
	}
	if _, err := s.PushedMeter(ctx, "damaged"); err == nil {
		t.Error("PushedMeter on a damaged row returned no error")
	}

	r := core.Reminder{Title: "Domain", Kind: core.ReminderRenewal, Rule: recur.Rule{Freq: recur.Yearly, Month: 12, Day: 30}}
	must(t, s.CreateReminder(ctx, &r, t0))
	damage(t, s, "UPDATE reminders SET rule = '{'")
	if _, err := s.Reminders(ctx); err == nil {
		t.Error("Reminders ended at a row whose rule does not parse")
	}
	if _, err := s.Reminder(ctx, r.ID); err == nil {
		t.Error("Reminder on a damaged rule returned no error")
	}
	// A reminder can survive without its lead days or a date that will not
	// parse: it fires on the day itself and nothing has been dealt with.
	damage(t, s, "UPDATE reminders SET rule = '{}', lead_days = 'null', done_through = 'soon'")
	back, err := s.Reminder(ctx, r.ID)
	must(t, err)
	if back.DoneThrough != nil || len(back.LeadDays) != 1 || back.LeadDays[0] != 0 {
		t.Fatalf("a reminder without lead days or a date = %+v", back)
	}

	inc := incident("inc_damaged", "mtr_x", core.IncidentLevel, "", t0)
	must(t, s.SaveIncident(ctx, inc))
	damage(t, s, "UPDATE incidents SET opened_at = 'abc'")
	if _, err := s.OpenIncidents(ctx); err == nil {
		t.Error("OpenIncidents ended at a row that does not scan")
	}
	if _, err := s.Incidents(ctx, IncidentFilter{}); err == nil {
		t.Error("Incidents ended at a row that does not scan")
	}
	if _, err := s.Incident(ctx, inc.ID); err == nil {
		t.Error("Incident on a damaged row returned no error")
	}

	agent := core.Agent{Name: "hermes", Scopes: []string{core.ScopeRead}, Enabled: true}
	plaintext, err := s.CreateAgent(ctx, &agent, t0)
	must(t, err)
	damage(t, s, "UPDATE agents SET created_at = 'abc'")
	if _, err := s.Agents(ctx); err == nil {
		t.Error("Agents ended at a row that does not scan")
	}
	if _, ok := s.Authenticate(ctx, plaintext, t0); ok {
		t.Error("an agent on a damaged row authenticated")
	}

	d := core.Delivery{Event: core.EventOpened, ChannelID: chn.ID, Message: []byte(`{}`), Status: core.DeliverySent, NotBefore: t0, CreatedAt: t0}
	must(t, s.Enqueue(ctx, &d))
	damage(t, s, "UPDATE deliveries SET created_at = 'abc'")
	if _, err := s.Deliveries(ctx, DeliveryFilter{}); err == nil {
		t.Error("Deliveries ended at a row that does not scan")
	}
	if _, err := s.Delivery(ctx, d.ID); err == nil {
		t.Error("Delivery on a damaged row returned no error")
	}
	if _, err := s.ChannelsHealth(ctx); err == nil {
		t.Error("ChannelsHealth ended at a row that does not scan")
	}
}

func TestADamagedReadingStopsTheNextSampleAndFailsTheHistory(t *testing.T) {
	s := open(t)
	m := pushed(t, s, "damaged")
	must(t, s.Record(ctx, &m, core.Reading{At: t0, Value: 1}, nil))
	damage(t, s, "UPDATE readings SET value = 'abc'")
	if err := s.Record(ctx, &m, core.Reading{At: t0.Add(time.Hour), Value: 2}, nil); err == nil {
		t.Fatal("a sample was written after a reading that cannot be read")
	}
	if n, err := s.ReadingCount(ctx, m.ID); err != nil || n != 1 {
		t.Fatalf("readings = %d, %v", n, err)
	}
	if *m.Value != 1 {
		t.Fatalf("the meter moved on a failed sample: %+v", m)
	}
	if _, err := s.Readings(ctx, m.ID, time.Unix(0, 0)); err == nil {
		t.Fatal("the history read past a row that does not scan")
	}
	// The meter's history is the meter's: a meter that is not there takes
	// no readings.
	if err := s.Record(ctx, &core.Meter{ID: "mtr_missing"}, core.Reading{At: t0, Value: 1}, nil); err == nil {
		t.Fatal("a reading was written for a meter that does not exist")
	}
	if err := s.ImportReadings(ctx, &core.Meter{ID: "mtr_missing"}, []core.Reading{{At: t0, Value: 1}}); err == nil {
		t.Fatal("readings were imported for a meter that does not exist")
	}

	// The same holds for a sampled account: its meter's history cannot be
	// read, so the sample is not saved and the account does not move.
	a := newAccount(t, s, "DeepSeek")
	_, err := s.SaveOutcome(ctx, a.ID, Outcome{At: t0, NextAt: t0.Add(time.Hour), Samples: []provider.Sample{sample("balance", 5)}})
	must(t, err)
	damage(t, s, "UPDATE readings SET value = 'abc'")
	later := t0.Add(time.Hour)
	if _, err := s.SaveOutcome(ctx, a.ID, Outcome{At: later, NextAt: later.Add(time.Hour), Samples: []provider.Sample{sample("balance", 3)}}); err == nil {
		t.Fatal("a sample was saved onto a history that cannot be read")
	}
	if got, _ := s.Account(ctx, a.ID); got.NextAt == nil || !got.NextAt.Equal(t0.Add(time.Hour)) {
		t.Fatalf("the account moved on a failed sample: %+v", got)
	}
}

// SaveOutcome is one transaction: the account's state and every meter's
// reading stand or fall together.
func TestAFailedSampleLeavesTheAccountAsItWas(t *testing.T) {
	s := open(t)
	a := newAccount(t, s, "DeepSeek")
	meters, err := s.SaveOutcome(ctx, a.ID, Outcome{At: t0, NextAt: t0.Add(time.Hour), Samples: []provider.Sample{sample("balance", 5)}})
	must(t, err)
	damage(t, s, "UPDATE meters SET sort = 'abc' WHERE id = ?", meters[0].ID)
	later := t0.Add(time.Hour)
	_, err = s.SaveOutcome(ctx, a.ID, Outcome{At: later, NextAt: later.Add(time.Hour), Samples: []provider.Sample{
		{Key: "tokens", Kind: core.Counter, Value: 1}, sample("balance", 3),
	}})
	if err == nil {
		t.Fatal("a sample was recorded onto a meter that cannot be read")
	}
	got, _ := s.Account(ctx, a.ID)
	if got.Status != core.StatusOK || got.NextAt == nil || !got.NextAt.Equal(t0.Add(time.Hour)) || got.SampledAt == nil || !got.SampledAt.Equal(t0) {
		t.Fatalf("the account moved on a failed sample: %+v", got)
	}
	if stats, _ := s.Stats(ctx); stats.Meters != 1 {
		t.Fatalf("the meter before the failing one was kept: %+v", stats)
	}
	if history := rows(t, s, meters[0].ID); len(history) != 1 || history[0].Value != 5 {
		t.Fatalf("history = %+v", history)
	}
}

// The schema version is stamped inside the migration's own transaction, so a
// migration that cannot apply leaves it where it was, and the error says
// which file did not apply.
func TestAMigrationThatCannotApplyNamesTheFileAndLeavesTheVersionAlone(t *testing.T) {
	s := open(t)
	// As if an earlier run had created the tables and never got to stamp
	// the version: the first script is applied again, onto tables that are
	// already there.
	_, err := s.db.Exec("PRAGMA user_version = 0")
	must(t, err)
	err = s.migrate(ctx)
	if err == nil || !strings.Contains(err.Error(), "0001_init.sql") {
		t.Fatalf("a migration that cannot apply: %v", err)
	}
	var version int
	must(t, s.db.QueryRow("PRAGMA user_version").Scan(&version))
	if version != 0 {
		t.Fatalf("the version was stamped by a failed migration: %d", version)
	}
}

// A definition damaged on disk must not take the whole catalog down: it is
// left out of the list, and loading it alone says which one is broken.
func TestADamagedProviderDefinitionIsLeftOutOfTheListAndNamedWhenLoadedAlone(t *testing.T) {
	s := open(t)
	must(t, s.SaveProvider(ctx, provider.Definition{ID: "relay", Name: "Relay"}, t0))
	damage(t, s, "INSERT INTO providers (id, definition, created_at, updated_at) VALUES ('broken', '{', 0, 0)")
	list, err := s.CustomProviders(ctx)
	must(t, err)
	if len(list) != 1 || list[0].ID != "relay" {
		t.Fatalf("catalog = %+v", list)
	}
	if _, err := s.CustomProvider(ctx, "broken"); err == nil || !strings.Contains(err.Error(), "broken") {
		t.Fatalf("loading the broken one: %v", err)
	}
}
