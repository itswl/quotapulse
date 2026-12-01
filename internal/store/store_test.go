package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/itswl/quotapulse/internal/core"
	"github.com/itswl/quotapulse/internal/provider"
	"github.com/itswl/quotapulse/internal/recur"
	"github.com/itswl/quotapulse/internal/secret"
)

var (
	ctx = context.Background()
	t0  = time.Date(2026, 11, 16, 2, 0, 0, 0, time.UTC)
)

func open(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "quotapulse.db"), secret.FromPassphrase("test"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func newAccount(t *testing.T, s *Store, name string) core.Account {
	t.Helper()
	a := core.Account{Name: name, Provider: "deepseek", Credential: map[string]string{"api_key": "sk-test-0001"}, Enabled: true}
	must(t, s.CreateAccount(ctx, &a, t0))
	return a
}

func TestOpenIsRepeatableAndRefusesANewerSchema(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "quotapulse.db")
	keys := secret.FromPassphrase("test")
	s, err := Open(path, keys)
	must(t, err)
	must(t, s.SetState(ctx, "marker", "kept"))
	must(t, s.Close())

	s, err = Open(path, keys)
	must(t, err)
	if got, ok, _ := s.State(ctx, "marker"); !ok || got != "kept" {
		t.Fatalf("state after reopen = %q, %v", got, ok)
	}
	_, err = s.db.Exec("PRAGMA user_version = 999")
	must(t, err)
	must(t, s.Close())

	// A database written by a newer build must not be opened and half understood.
	if _, err := Open(path, keys); err == nil {
		t.Fatal("a newer schema was opened")
	}
}

func TestSettings(t *testing.T) {
	s := open(t)
	got, err := s.Settings(ctx)
	must(t, err)
	if got.SampleSeconds != 1800 || got.ReminderTime != "09:00" || got.FX == nil {
		t.Fatalf("defaults = %+v", got)
	}
	got.Timezone, got.Language, got.BaseCurrency = "Asia/Shanghai", "zh", "CNY"
	got.FX = map[string]float64{"USD": 7.16}
	must(t, s.SaveSettings(ctx, got))
	back, err := s.Settings(ctx)
	must(t, err)
	if back.Timezone != "Asia/Shanghai" || back.FX["USD"] != 7.16 || back.Location().String() != "Asia/Shanghai" {
		t.Fatalf("saved = %+v", back)
	}
	bad := back
	bad.Timezone, bad.SampleSeconds = "Mars/Olympus", 5
	if err := s.SaveSettings(ctx, bad); err == nil {
		t.Fatal("invalid settings were saved")
	}
}

func TestAccountsAreSealedAndUnique(t *testing.T) {
	s := open(t)
	a := newAccount(t, s, "DeepSeek")
	if a.ID == "" || a.Status != core.StatusPending {
		t.Fatalf("created = %+v", a)
	}

	var raw []byte
	must(t, s.db.QueryRow("SELECT credential FROM accounts WHERE id = ?", a.ID).Scan(&raw))
	if bytes.Contains(raw, []byte("sk-test")) {
		t.Fatalf("the credential is stored in the clear: %s", raw)
	}

	dup := core.Account{Name: "deepseek", Provider: "deepseek", Credential: map[string]string{}}
	if err := s.CreateAccount(ctx, &dup, t0); !errors.Is(err, ErrConflict) {
		t.Fatalf("names differ only by case: %v", err)
	}

	got, err := s.Account(ctx, a.ID)
	must(t, err)
	if got.Credential["api_key"] != "sk-test-0001" || got.Unreadable {
		t.Fatalf("loaded = %+v", got)
	}
	got.Name, got.Group, got.Interval, got.Enabled = "DeepSeek main", "AI", 600, false
	got.Credential["api_key"] = "sk-test-0002"
	must(t, s.UpdateAccount(ctx, got, t0.Add(time.Minute)))
	back, _ := s.AccountByName(ctx, "deepseek MAIN")
	if back.Group != "AI" || back.Interval != 600 || back.Enabled || back.Credential["api_key"] != "sk-test-0002" {
		t.Fatalf("updated = %+v", back)
	}
	if !back.UpdatedAt.After(back.CreatedAt) {
		t.Error("updated_at did not move")
	}

	if _, err := s.Account(ctx, "acc_missing"); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing account: %v", err)
	}
	if err := s.UpdateAccount(ctx, core.Account{ID: "acc_missing", Credential: map[string]string{}}, t0); !errors.Is(err, ErrNotFound) {
		t.Errorf("update missing: %v", err)
	}
}

func TestCredentialSealedWithAnotherSecretIsFlaggedNotFatal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "quotapulse.db")
	s, err := Open(path, secret.FromPassphrase("first"))
	must(t, err)
	a := core.Account{Name: "A", Provider: "deepseek", Credential: map[string]string{"api_key": "sk-test-0001"}, Enabled: true}
	must(t, s.CreateAccount(ctx, &a, t0))
	must(t, s.Close())

	s, err = Open(path, secret.FromPassphrase("second"))
	must(t, err)
	defer s.Close()
	accounts, err := s.Accounts(ctx)
	must(t, err)
	if len(accounts) != 1 || !accounts[0].Unreadable || len(accounts[0].Credential) != 0 {
		t.Fatalf("accounts = %+v", accounts)
	}
}

func sample(key string, value float64) provider.Sample {
	return provider.Sample{Key: key, Name: "Balance", NameZH: "余额", Kind: core.Balance, Unit: "CNY", Value: value}
}

func TestSaveOutcome(t *testing.T) {
	s := open(t)
	a := newAccount(t, s, "DeepSeek")

	due, err := s.DueAccounts(ctx, t0)
	must(t, err)
	if len(due) != 1 {
		t.Fatalf("a new account is due at once: %+v", due)
	}

	window := int64(18000)
	reset := t0.Add(3 * time.Hour)
	meters, err := s.SaveOutcome(ctx, a.ID, Outcome{
		At: t0, NextAt: t0.Add(30 * time.Minute), Latency: 439 * time.Millisecond, Language: "zh",
		Samples: []provider.Sample{
			sample("balance-cny", 547.67),
			{Key: "tokens-5h", Name: "5-hour window", Kind: core.Quota, Unit: "%", Value: 99, Limit: core.Ptr(100.0), ResetsAt: &reset, Window: &window},
		},
	})
	must(t, err)
	if len(meters) != 2 || meters[0].Name != "余额" || meters[1].Name != "5-hour window" {
		t.Fatalf("meters = %+v", meters)
	}
	if *meters[1].Limit != 100 || *meters[1].Window != 18000 || !meters[1].ResetsAt.Equal(reset) {
		t.Errorf("quota meter = %+v", meters[1])
	}

	got, _ := s.Account(ctx, a.ID)
	if got.Status != core.StatusOK || got.Failures != 0 || *got.LatencyMs != 439 || !got.NextAt.Equal(t0.Add(30*time.Minute)) {
		t.Fatalf("account = %+v", got)
	}
	if due, _ := s.DueAccounts(ctx, t0.Add(29*time.Minute)); len(due) != 0 {
		t.Errorf("not due yet: %+v", due)
	}
	if due, _ := s.DueAccounts(ctx, t0.Add(30*time.Minute)); len(due) != 1 {
		t.Errorf("due now: %+v", due)
	}

	// A second sample reuses the meters, and keeps a name the user changed.
	balance := meters[0]
	balance.Name = "主账户"
	must(t, s.UpdateMeter(ctx, balance, t0))
	meters, err = s.SaveOutcome(ctx, a.ID, Outcome{
		At: t0.Add(30 * time.Minute), NextAt: t0.Add(time.Hour),
		Samples: []provider.Sample{sample("balance-cny", 540)},
	})
	must(t, err)
	if len(meters) != 1 || meters[0].ID != balance.ID || meters[0].Name != "主账户" || *meters[0].Value != 540 {
		t.Fatalf("second sample = %+v", meters)
	}
	if all, _ := s.MetersOf(ctx, a.ID); len(all) != 2 {
		t.Errorf("meters of the account = %+v", all)
	}

	// Failures count up and keep the last good time.
	for i := 1; i <= 2; i++ {
		_, err = s.SaveOutcome(ctx, a.ID, Outcome{At: t0.Add(time.Duration(i) * time.Hour), NextAt: t0.Add(2 * time.Hour), Err: "HTTP 401: bad key"})
		must(t, err)
	}
	got, _ = s.Account(ctx, a.ID)
	if got.Status != core.StatusFailing || got.Failures != 2 || got.LastError != "HTTP 401: bad key" {
		t.Fatalf("failing account = %+v", got)
	}
	if !got.SucceededAt.Equal(t0.Add(30 * time.Minute)) {
		t.Errorf("succeeded_at moved on a failure: %v", got.SucceededAt)
	}

	// Disabled accounts are never due.
	got.Enabled = false
	must(t, s.UpdateAccount(ctx, got, t0))
	if due, _ := s.DueAccounts(ctx, t0.Add(24*time.Hour)); len(due) != 0 {
		t.Errorf("a disabled account was due: %+v", due)
	}

	if _, err := s.SaveOutcome(ctx, "acc_missing", Outcome{At: t0, NextAt: t0}); !errors.Is(err, ErrNotFound) {
		t.Errorf("outcome for a missing account: %v", err)
	}
}

func pushed(t *testing.T, s *Store, key string) core.Meter {
	t.Helper()
	m := core.Meter{Key: key, Name: key, Kind: core.Balance, Unit: "USD"}
	must(t, s.CreateMeter(ctx, &m, t0))
	return m
}

func rows(t *testing.T, s *Store, id string) []core.Reading {
	t.Helper()
	readings, err := s.Readings(ctx, id, time.Unix(0, 0))
	must(t, err)
	return readings
}

func TestFlatRunsAreStoredAsTwoRows(t *testing.T) {
	s := open(t)
	m := pushed(t, s, "flat")
	at := func(h int) time.Time { return t0.Add(time.Duration(h) * time.Hour) }
	record := func(h int, value float64) {
		t.Helper()
		must(t, s.Record(ctx, &m, core.Reading{At: at(h), Value: value}, nil))
	}

	for h := 0; h < 10; h++ {
		record(h, 100)
	}
	got := rows(t, s, m.ID)
	if len(got) != 2 || !got[0].At.Equal(at(0)) || !got[1].At.Equal(at(9)) {
		t.Fatalf("ten identical samples should be two rows, got %+v", got)
	}

	// A change starts a new run; the run before it keeps both of its ends,
	// so the chart shows exactly when the drop happened.
	record(10, 90)
	record(11, 90)
	record(12, 90)
	record(13, 80)
	got = rows(t, s, m.ID)
	want := []struct {
		h int
		v float64
	}{{0, 100}, {9, 100}, {10, 90}, {12, 90}, {13, 80}}
	if len(got) != len(want) {
		t.Fatalf("rows = %+v", got)
	}
	for i, w := range want {
		if !got[i].At.Equal(at(w.h)) || got[i].Value != w.v {
			t.Errorf("row %d = %+v, want hour %d value %v", i, got[i], w.h, w.v)
		}
	}
	if *m.Value != 80 || !m.SampledAt.Equal(at(13)) {
		t.Errorf("meter = %+v", m)
	}
	stored, _ := s.Meter(ctx, m.ID)
	if *stored.Value != 80 || !stored.SampledAt.Equal(at(13)) {
		t.Errorf("stored meter = %+v", stored)
	}
}

func TestALimitChangeBreaksARun(t *testing.T) {
	s := open(t)
	m := pushed(t, s, "quota")
	for i, limit := range []float64{100, 100, 100, 200, 200} {
		must(t, s.Record(ctx, &m, core.Reading{At: t0.Add(time.Duration(i) * time.Hour), Value: 50, Limit: &limit}, nil))
	}
	// 100,100,100 folds to two rows; the limit change starts over.
	if got := rows(t, s, m.ID); len(got) != 4 || *got[1].Limit != 100 || *got[2].Limit != 200 {
		t.Fatalf("rows = %+v", got)
	}
}

func TestALateReadingDoesNotBecomeCurrent(t *testing.T) {
	s := open(t)
	m := pushed(t, s, "late")
	must(t, s.Record(ctx, &m, core.Reading{At: t0, Value: 50}, nil))
	must(t, s.Record(ctx, &m, core.Reading{At: t0.Add(-time.Hour), Value: 70}, nil))
	if *m.Value != 50 || !m.SampledAt.Equal(t0) {
		t.Fatalf("meter = %+v", m)
	}
	if got := rows(t, s, m.ID); len(got) != 2 || got[0].Value != 70 {
		t.Fatalf("history = %+v", got)
	}
	// The same second twice replaces, not duplicates.
	must(t, s.Record(ctx, &m, core.Reading{At: t0, Value: 49}, nil))
	if got := rows(t, s, m.ID); len(got) != 2 || got[1].Value != 49 {
		t.Fatalf("history = %+v", got)
	}
}

func TestReadingsIncludeTheOneBeforeTheWindow(t *testing.T) {
	s := open(t)
	m := pushed(t, s, "window")
	for h := 0; h < 6; h++ {
		must(t, s.Record(ctx, &m, core.Reading{At: t0.Add(time.Duration(h) * time.Hour), Value: float64(100 - h)}, nil))
	}
	got, err := s.Readings(ctx, m.ID, t0.Add(150*time.Minute))
	must(t, err)
	if len(got) != 4 || got[0].Value != 98 {
		t.Fatalf("want the reading before the window plus three inside, got %+v", got)
	}
	exact, _ := s.Readings(ctx, m.ID, t0.Add(3*time.Hour))
	if len(exact) != 4 || exact[0].Value != 98 {
		t.Fatalf("a reading exactly on the boundary still needs its predecessor: %+v", exact)
	}
	all, _ := s.Readings(ctx, m.ID, t0.Add(-time.Hour))
	if len(all) != 6 {
		t.Fatalf("nothing before the window: %+v", all)
	}
	bounded, _ := s.ReadingsBetween(ctx, m.ID, t0, t0.Add(2*time.Hour))
	if len(bounded) != 3 {
		t.Fatalf("bounded = %+v", bounded)
	}
	if n, _ := s.ReadingCount(ctx, m.ID); n != 6 {
		t.Errorf("count = %d", n)
	}
}

func TestMeterKeysAndCascade(t *testing.T) {
	s := open(t)
	pushed(t, s, "claude-code")
	dup := core.Meter{Key: "claude-code", Name: "x", Kind: core.Counter}
	if err := s.CreateMeter(ctx, &dup, t0); !errors.Is(err, ErrConflict) {
		t.Fatalf("two pushed meters with one key: %v", err)
	}
	if got, err := s.PushedMeter(ctx, "claude-code"); err != nil || got.AccountID != "" {
		t.Fatalf("pushed meter = %+v, %v", got, err)
	}

	// The same key under two accounts is fine: keys are per account.
	a, b := newAccount(t, s, "A"), newAccount(t, s, "B")
	for _, acc := range []core.Account{a, b} {
		_, err := s.SaveOutcome(ctx, acc.ID, Outcome{At: t0, NextAt: t0, Samples: []provider.Sample{sample("balance", 1)}})
		must(t, err)
	}
	if got, err := s.MeterByKey(ctx, a.ID, "balance"); err != nil || got.AccountID != a.ID {
		t.Fatalf("by key = %+v, %v", got, err)
	}

	rules := core.Rules{Low: core.Ptr(50.0), RunwayDays: core.Ptr(0.0), Anomaly: core.Ptr(false), Budget: core.Ptr(300.0), Pace: true}
	m, _ := s.MeterByKey(ctx, a.ID, "balance")
	m.Rules, m.MutedUntil, m.Hidden, m.Sort = rules, core.Ptr(t0.Add(time.Hour)), true, 7
	must(t, s.UpdateMeter(ctx, m, t0))
	back, _ := s.Meter(ctx, m.ID)
	if *back.Rules.Low != 50 || *back.Rules.RunwayDays != 0 || *back.Rules.Anomaly || *back.Rules.Budget != 300 || !back.Rules.Pace {
		t.Fatalf("rules = %+v", back.Rules)
	}
	if !back.Hidden || back.Sort != 7 || !back.MutedUntil.Equal(t0.Add(time.Hour)) {
		t.Fatalf("meter = %+v", back)
	}

	must(t, s.DeleteAccount(ctx, a.ID))
	if _, err := s.Meter(ctx, m.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the meter outlived its account: %v", err)
	}
	if n, _ := s.ReadingCount(ctx, m.ID); n != 0 {
		t.Fatalf("readings outlived their meter: %d", n)
	}
	if all, _ := s.Meters(ctx); len(all) != 2 {
		t.Fatalf("other meters must stay: %+v", all)
	}
}

func TestReminders(t *testing.T) {
	s := open(t)
	r := core.Reminder{
		Title: "Domain", Kind: core.ReminderRenewal,
		Rule:     recur.Rule{Freq: recur.Yearly, Calendar: recur.LunarCal, Month: 12, Day: 30, Since: 1990},
		LeadDays: []int{7, 1, 0}, Amount: core.Ptr(68.5), Currency: "CNY", Group: "infra", Notes: "auto-renew is off",
		DoneThrough: core.Ptr(recur.NewDate(2026, 2, 16)), Enabled: true,
	}
	must(t, s.CreateReminder(ctx, &r, t0))
	got, err := s.Reminder(ctx, r.ID)
	must(t, err)
	if got.Rule != r.Rule || len(got.LeadDays) != 3 || *got.Amount != 68.5 || got.DoneThrough.String() != "2026-02-16" || got.SnoozedUntil != nil {
		t.Fatalf("loaded = %+v", got)
	}
	got.DoneThrough, got.SnoozedUntil, got.Amount, got.Enabled = nil, core.Ptr(recur.NewDate(2026, 12, 1)), nil, false
	must(t, s.UpdateReminder(ctx, got, t0))
	back, _ := s.Reminder(ctx, r.ID)
	if back.DoneThrough != nil || back.SnoozedUntil.String() != "2026-12-01" || back.Amount != nil || back.Enabled {
		t.Fatalf("updated = %+v", back)
	}
	if all, _ := s.Reminders(ctx); len(all) != 1 {
		t.Fatalf("list = %+v", all)
	}
	must(t, s.DeleteReminder(ctx, r.ID))
	if err := s.DeleteReminder(ctx, r.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete: %v", err)
	}
}

func incident(id, subject, kind, dedup string, opened time.Time) core.Incident {
	subjectType := core.SubjectMeter
	if kind == core.IncidentDue {
		subjectType = core.SubjectReminder
	}
	return core.Incident{
		ID: id, SubjectType: subjectType, SubjectID: subject, Kind: kind, Dedup: dedup,
		Severity: core.Warning, State: core.StateOpen, Reason: core.ReasonRunway, Title: "DeepSeek",
		Data: map[string]any{"value": 12.5}, OpenedAt: opened, UpdatedAt: opened,
	}
}

func TestIncidents(t *testing.T) {
	s := open(t)
	first := incident("inc_1", "mtr_a", core.IncidentLevel, "", t0)
	must(t, s.SaveIncident(ctx, first))

	// One open incident per subject, kind and occurrence — enforced here,
	// whatever the caller believes.
	if err := s.SaveIncident(ctx, incident("inc_2", "mtr_a", core.IncidentLevel, "", t0)); !errors.Is(err, ErrConflict) {
		t.Fatalf("a duplicate open incident was stored: %v", err)
	}
	must(t, s.SaveIncident(ctx, incident("inc_3", "mtr_a", core.IncidentBudget, "", t0.Add(time.Minute))))
	must(t, s.SaveIncident(ctx, incident("inc_4", "mtr_b", core.IncidentLevel, "", t0.Add(2*time.Minute))))
	must(t, s.SaveIncident(ctx, incident("inc_5", "rem_a", core.IncidentDue, "2026-12-24", t0.Add(3*time.Minute))))
	must(t, s.SaveIncident(ctx, incident("inc_6", "rem_a", core.IncidentDue, "2027-12-13", t0.Add(4*time.Minute))))

	first.Severity, first.State, first.Reason = core.Critical, core.StateResolved, core.ReasonLow
	first.ResolvedAt, first.AckedAt, first.NotifiedAt, first.NotifyCount = core.Ptr(t0.Add(time.Hour)), core.Ptr(t0), core.Ptr(t0), 2
	first.Data["value"] = 3.0
	must(t, s.SaveIncident(ctx, first))
	got, err := s.Incident(ctx, "inc_1")
	must(t, err)
	if got.Severity != core.Critical || got.State != core.StateResolved || got.NotifyCount != 2 || got.Data["value"] != 3.0 || got.ResolvedAt == nil {
		t.Fatalf("updated = %+v", got)
	}

	// Once resolved, the same subject may open again.
	must(t, s.SaveIncident(ctx, incident("inc_7", "mtr_a", core.IncidentLevel, "", t0.Add(5*time.Minute))))

	open, _ := s.OpenIncidents(ctx)
	if len(open) != 5 || open[0].ID != "inc_3" {
		t.Fatalf("open = %d, first %s", len(open), open[0].ID)
	}
	of, _ := s.OpenIncidentsOf(ctx, core.SubjectMeter, "mtr_a")
	if len(of) != 2 {
		t.Fatalf("open on mtr_a = %+v", of)
	}

	newest, _ := s.Incidents(ctx, IncidentFilter{Limit: 2})
	if len(newest) != 2 || newest[0].ID != "inc_7" || newest[1].ID != "inc_6" {
		t.Fatalf("newest first: %s %s", newest[0].ID, newest[1].ID)
	}
	older, _ := s.Incidents(ctx, IncidentFilter{Before: newest[1].OpenedAt})
	if len(older) != 4 || older[0].ID != "inc_5" {
		t.Fatalf("paging back: %d, first %s", len(older), older[0].ID)
	}
	resolved, _ := s.Incidents(ctx, IncidentFilter{State: core.StateResolved})
	if len(resolved) != 1 || resolved[0].ID != "inc_1" {
		t.Fatalf("resolved = %+v", resolved)
	}
	subject, _ := s.Incidents(ctx, IncidentFilter{SubjectType: core.SubjectReminder, SubjectID: "rem_a"})
	if len(subject) != 2 {
		t.Fatalf("by subject = %+v", subject)
	}
}

func TestChannelsAndDeliveries(t *testing.T) {
	s := open(t)
	c := core.Channel{
		Name: "Feishu", Type: "feishu", Config: map[string]string{"url": "https://hook.example/secret-path-0001"},
		Topics: []string{core.TopicMeters, core.TopicDates}, MinSeverity: core.Warning, Enabled: true,
	}
	must(t, s.CreateChannel(ctx, &c, t0))
	var raw []byte
	must(t, s.db.QueryRow("SELECT config FROM channels WHERE id = ?", c.ID).Scan(&raw))
	if bytes.Contains(raw, []byte("secret-path")) {
		t.Fatalf("the webhook URL is stored in the clear: %s", raw)
	}
	got, err := s.Channel(ctx, c.ID)
	must(t, err)
	if got.Config["url"] != c.Config["url"] || len(got.Topics) != 2 || got.MinSeverity != core.Warning {
		t.Fatalf("loaded = %+v", got)
	}
	if !got.Wants(core.TopicMeters, core.Critical) || got.Wants(core.TopicMeters, core.Info) || got.Wants(core.TopicDigest, core.Critical) {
		t.Error("Wants must follow topics and the severity floor")
	}
	dup := core.Channel{Name: "FEISHU", Type: "feishu", Config: map[string]string{}}
	if err := s.CreateChannel(ctx, &dup, t0); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate channel name: %v", err)
	}

	enqueue := func(incidentID string, notBefore time.Time) core.Delivery {
		t.Helper()
		d := core.Delivery{
			IncidentID: incidentID, Event: core.EventOpened, ChannelID: c.ID, Channel: c.Name,
			Message: []byte(`{"title":"x"}`), NotBefore: notBefore, CreatedAt: t0,
		}
		must(t, s.Enqueue(ctx, &d))
		return d
	}
	now := enqueue("inc_1", t0)
	later := enqueue("inc_1", t0.Add(6*time.Hour)) // held back by quiet hours
	other := enqueue("inc_2", t0)
	if now.ID == 0 || later.ID <= now.ID {
		t.Fatalf("ids = %d %d", now.ID, later.ID)
	}

	due, err := s.DueDeliveries(ctx, t0, 10)
	must(t, err)
	if len(due) != 2 || due[0].ID != now.ID || due[1].ID != other.ID || string(due[0].Message) != `{"title":"x"}` {
		t.Fatalf("due = %+v", due)
	}

	now.Status, now.Attempts, now.SentAt = core.DeliverySent, 1, core.Ptr(t0.Add(time.Second))
	must(t, s.SaveDelivery(ctx, now))
	other.Status, other.Attempts, other.LastError = core.DeliveryFailed, 6, "HTTP 400"
	must(t, s.SaveDelivery(ctx, other))

	// The incident recovered before its held-back message went out.
	dropped, err := s.DropPendingFor(ctx, "inc_1", "resolved before it was sent")
	must(t, err)
	if dropped != 1 {
		t.Fatalf("dropped = %d", dropped)
	}
	back, _ := s.Delivery(ctx, later.ID)
	if back.Status != core.DeliveryDropped || back.LastError == "" {
		t.Fatalf("held-back delivery = %+v", back)
	}
	if sent, _ := s.Delivery(ctx, now.ID); sent.Status != core.DeliverySent {
		t.Fatalf("a sent delivery was touched: %+v", sent)
	}

	log, _ := s.Deliveries(ctx, DeliveryFilter{IncidentID: "inc_1"})
	if len(log) != 2 || log[0].ID != later.ID {
		t.Fatalf("log = %+v", log)
	}
	page, _ := s.Deliveries(ctx, DeliveryFilter{BeforeID: other.ID, Limit: 1})
	if len(page) != 1 || page[0].ID != later.ID {
		t.Fatalf("page = %+v", page)
	}

	health, err := s.ChannelsHealth(ctx)
	must(t, err)
	if h := health[c.ID]; h.LastStatus != core.DeliveryFailed || h.FailedInARow != 1 || h.LastError != "HTTP 400" {
		t.Fatalf("health = %+v", h)
	}

	// Deleting a channel drops what is queued for it and keeps the history.
	pending := enqueue("inc_3", t0.Add(time.Hour))
	must(t, s.DeleteChannel(ctx, c.ID))
	if d, _ := s.Delivery(ctx, pending.ID); d.Status != core.DeliveryDropped {
		t.Fatalf("queued delivery of a deleted channel = %+v", d)
	}
	if all, _ := s.Deliveries(ctx, DeliveryFilter{}); len(all) != 4 {
		t.Fatalf("history must survive the channel: %d", len(all))
	}
}

func TestChannelHealthCountsTheFailingStreak(t *testing.T) {
	s := open(t)
	for i, status := range []string{core.DeliverySent, core.DeliveryFailed, core.DeliverySent, core.DeliveryFailed, core.DeliveryFailed, core.DeliveryFailed} {
		d := core.Delivery{Event: core.EventOpened, ChannelID: "chn_a", Message: []byte(`{}`), Status: status, NotBefore: t0, CreatedAt: t0.Add(time.Duration(i) * time.Minute)}
		must(t, s.Enqueue(ctx, &d))
	}
	health, _ := s.ChannelsHealth(ctx)
	if h := health["chn_a"]; h.FailedInARow != 3 || h.LastStatus != core.DeliveryFailed {
		t.Fatalf("health = %+v", h)
	}
}

func TestAgents(t *testing.T) {
	s := open(t)
	tok := core.Agent{Name: "hermes", Scopes: []string{core.ScopeRead}, Enabled: true}
	plaintext, err := s.CreateAgent(ctx, &tok, t0)
	must(t, err)

	var stored string
	must(t, s.db.QueryRow("SELECT hash FROM agents WHERE id = ?", tok.ID).Scan(&stored))
	if stored == plaintext || stored != secret.HashToken(plaintext) {
		t.Fatal("only the hash may be stored")
	}

	got, ok := s.Authenticate(ctx, plaintext, t0.Add(time.Hour))
	if !ok || got.Name != "hermes" || !got.Allows(core.ScopeRead) || got.Allows(core.ScopeAct) {
		t.Fatalf("authenticated = %+v, %v", got, ok)
	}
	for _, wrong := range []string{"", "qp_wrong", plaintext + "x"} {
		if _, ok := s.Authenticate(ctx, wrong, t0); ok {
			t.Errorf("%q authenticated", wrong)
		}
	}

	// last_seen_at moves, but not on every request.
	list, _ := s.Agents(ctx)
	if list[0].LastSeenAt == nil || !list[0].LastSeenAt.Equal(t0.Add(time.Hour)) {
		t.Fatalf("last seen = %v", list[0].LastSeenAt)
	}
	s.Authenticate(ctx, plaintext, t0.Add(time.Hour+10*time.Second))
	list, _ = s.Agents(ctx)
	if !list[0].LastSeenAt.Equal(t0.Add(time.Hour)) {
		t.Errorf("last seen was rewritten within a minute: %v", list[0].LastSeenAt)
	}

	// A key that already exists elsewhere can be carried over as it is.
	legacy := core.Agent{Name: "magpie", Scopes: []string{core.ScopeRead}, ExpiresAt: core.Ptr(t0.Add(24 * time.Hour)), Enabled: true}
	must(t, s.ImportAgent(ctx, &legacy, "legacy-key-0001", t0))
	if _, ok := s.Authenticate(ctx, "legacy-key-0001", t0); !ok {
		t.Fatal("an imported key must authenticate")
	}
	if _, ok := s.Authenticate(ctx, "legacy-key-0001", t0.Add(24*time.Hour)); ok {
		t.Fatal("an expired token authenticated")
	}
	if err := s.ImportAgent(ctx, &core.Agent{Name: "again"}, "legacy-key-0001", t0); !errors.Is(err, ErrConflict) {
		t.Fatalf("the same key twice: %v", err)
	}

	admin := core.Agent{Scopes: []string{core.ScopeAdmin}}
	if !admin.Allows(core.ScopeIngest) || !admin.Allows(core.ScopeRead) {
		t.Error("admin carries every scope")
	}

	// A disabled agent keeps its key on file and is refused.
	tok.Enabled = false
	must(t, s.UpdateAgent(ctx, tok, t0))
	if _, ok := s.Authenticate(ctx, plaintext, t0); ok {
		t.Fatal("a disabled agent authenticated")
	}
	tok.Enabled = true
	must(t, s.UpdateAgent(ctx, tok, t0))

	// A new key replaces the old one at once.
	rotated, prefix, err := s.RotateKey(ctx, tok.ID, t0)
	must(t, err)
	if _, ok := s.Authenticate(ctx, plaintext, t0); ok {
		t.Fatal("the old key still works after a rotation")
	}
	if got, ok := s.Authenticate(ctx, rotated, t0); !ok || got.ID != tok.ID || got.Prefix != prefix {
		t.Fatalf("the new key = %+v, %v", got, ok)
	}

	// The feed's cursor only moves forward.
	must(t, s.SetCursor(ctx, tok.ID, 7))
	must(t, s.SetCursor(ctx, tok.ID, 3))
	if got, _ := s.Agent(ctx, tok.ID); got.Cursor != 7 {
		t.Fatalf("cursor = %d", got.Cursor)
	}

	must(t, s.DeleteAgent(ctx, tok.ID))
	if _, ok := s.Authenticate(ctx, rotated, t0); ok {
		t.Fatal("a removed agent authenticated")
	}
}

func TestCustomProviders(t *testing.T) {
	s := open(t)
	def := provider.Definition{
		ID: "relay", Name: "My relay", Builtin: true, Checked: provider.CheckedLive,
		Fields:  []provider.Field{{Key: "api_key", Label: "API Key", Secret: true}},
		Request: provider.Request{URL: "https://relay.example/balance", Auth: provider.Auth{Type: provider.AuthBearer}},
		Extract: "{value: .balance}",
	}
	must(t, s.SaveProvider(ctx, def, t0))
	got, err := s.CustomProvider(ctx, "relay")
	must(t, err)
	// A saved definition can never pass itself off as a verified built-in.
	if got.Builtin || got.Checked != "" || got.Extract != def.Extract {
		t.Fatalf("loaded = %+v", got)
	}
	def.Name = "Renamed"
	must(t, s.SaveProvider(ctx, def, t0))
	list, _ := s.CustomProviders(ctx)
	if len(list) != 1 || list[0].Name != "Renamed" {
		t.Fatalf("list = %+v", list)
	}

	a := core.Account{Name: "A", Provider: "relay", Credential: map[string]string{}}
	must(t, s.CreateAccount(ctx, &a, t0))
	if n, _ := s.ProviderInUse(ctx, "relay"); n != 1 {
		t.Errorf("in use = %d", n)
	}
	must(t, s.DeleteProvider(ctx, "relay"))
	if _, err := s.CustomProvider(ctx, "relay"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("after delete: %v", err)
	}
}

func TestPruneKeepsEachMetersNewestReading(t *testing.T) {
	s := open(t)
	old, live := pushed(t, s, "old"), pushed(t, s, "live")
	long := t0.Add(-800 * 24 * time.Hour)
	must(t, s.Record(ctx, &old, core.Reading{At: long, Value: 1}, nil))
	must(t, s.Record(ctx, &old, core.Reading{At: long.Add(time.Hour), Value: 2}, nil))
	must(t, s.Record(ctx, &live, core.Reading{At: long, Value: 5}, nil))
	must(t, s.Record(ctx, &live, core.Reading{At: t0, Value: 4}, nil))

	closed := incident("inc_old", "mtr_x", core.IncidentLevel, "", long)
	closed.State, closed.ResolvedAt = core.StateResolved, core.Ptr(long.Add(time.Hour))
	must(t, s.SaveIncident(ctx, closed))
	must(t, s.SaveIncident(ctx, incident("inc_open", "mtr_y", core.IncidentLevel, "", long)))
	for _, status := range []string{core.DeliverySent, core.DeliveryPending} {
		d := core.Delivery{Event: core.EventOpened, ChannelID: "chn_a", Message: []byte(`{}`), Status: status, NotBefore: long, CreatedAt: long}
		must(t, s.Enqueue(ctx, &d))
	}

	removed, err := s.Prune(ctx, t0.Add(-730*24*time.Hour))
	must(t, err)
	if removed != 2 {
		t.Fatalf("removed %d readings, want 2", removed)
	}
	// A meter that has not moved in two years still has its current value.
	if got := rows(t, s, old.ID); len(got) != 1 || got[0].Value != 2 {
		t.Fatalf("old meter = %+v", got)
	}
	if got := rows(t, s, live.ID); len(got) != 1 || got[0].Value != 4 {
		t.Fatalf("live meter = %+v", got)
	}
	if _, err := s.Incident(ctx, "inc_old"); !errors.Is(err, ErrNotFound) {
		t.Error("an old closed incident was kept")
	}
	if _, err := s.Incident(ctx, "inc_open"); err != nil {
		t.Error("an open incident must never be pruned, however old")
	}
	if left, _ := s.Deliveries(ctx, DeliveryFilter{}); len(left) != 1 || left[0].Status != core.DeliveryPending {
		t.Fatalf("deliveries = %+v", left)
	}
}

func TestBackupStatsAndEmpty(t *testing.T) {
	s := open(t)
	if empty, err := s.Empty(ctx); err != nil || !empty {
		t.Fatalf("a new database is empty: %v, %v", empty, err)
	}
	a := newAccount(t, s, "A")
	_, err := s.SaveOutcome(ctx, a.ID, Outcome{At: t0, NextAt: t0, Samples: []provider.Sample{sample("balance", 9)}})
	must(t, err)
	if empty, _ := s.Empty(ctx); empty {
		t.Fatal("not empty any more")
	}
	stats, err := s.Stats(ctx)
	must(t, err)
	if stats.Accounts != 1 || stats.Meters != 1 || stats.Readings != 1 || stats.Bytes == 0 {
		t.Fatalf("stats = %+v", stats)
	}

	target := filepath.Join(t.TempDir(), "backup.db")
	must(t, s.Backup(ctx, target))
	must(t, s.Backup(ctx, target)) // overwriting yesterday's file must work

	copyDB, err := sql.Open("sqlite", "file:"+target)
	must(t, err)
	defer copyDB.Close()
	var n int
	must(t, copyDB.QueryRow("SELECT COUNT(*) FROM readings").Scan(&n))
	if n != 1 {
		t.Fatalf("backup holds %d readings", n)
	}
}

// The database holds what someone depends on and the dates in their life;
// nobody else on the machine should be able to read it.
func TestTheDatabaseFileIsPrivate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("file modes mean something else there")
	}
	path := filepath.Join(t.TempDir(), "data", "quotapulse.db")
	// Made under a permissive umask by an earlier version, say.
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	st, err := Open(path, secret.FromPassphrase("test"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode&0o077 != 0 {
		t.Errorf("the database is readable by others: %v", mode)
	}
}

func TestOpenKeepsThePathAndRefusesOneItCannotCreate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data", "quotapulse.db")
	s, err := Open(path, secret.FromPassphrase("test"))
	must(t, err)
	defer s.Close()
	if s.Path() != path {
		t.Fatalf("Path = %q, want %q", s.Path(), path)
	}
	// A database cannot live under a file, and the error says so.
	blocker := filepath.Join(t.TempDir(), "file")
	must(t, os.WriteFile(blocker, nil, 0o600))
	if _, err := Open(filepath.Join(blocker, "quotapulse.db"), secret.FromPassphrase("test")); err == nil || !strings.Contains(err.Error(), "create data directory") {
		t.Fatalf("a path under a file: %v", err)
	}
}

func TestSecretsAreSealedAndSayWhetherThereIsOne(t *testing.T) {
	s := open(t)
	var got map[string]string
	if ok, err := s.Secret(ctx, "oauth", &got); err != nil || ok {
		t.Fatalf("a secret that was never set: %+v, %v, %v", got, ok, err)
	}
	want := map[string]string{"refresh_token": "rt-test-1001"}
	must(t, s.SetSecret(ctx, "oauth", want))
	if raw, _, _ := s.State(ctx, "oauth"); strings.Contains(raw, want["refresh_token"]) {
		t.Fatalf("the secret is stored in the clear: %q", raw)
	}
	var back map[string]string
	if ok, err := s.Secret(ctx, "oauth", &back); err != nil || !ok || back["refresh_token"] != "rt-test-1001" {
		t.Fatalf("loaded = %+v, %v, %v", back, ok, err)
	}
	// A value that cannot be JSON is refused before anything is sealed,
	// and what was there stays.
	if err := s.SetSecret(ctx, "oauth", make(chan int)); err == nil {
		t.Fatal("a channel was sealed as a secret")
	}
	if ok, err := s.Secret(ctx, "oauth", &back); err != nil || !ok || back["refresh_token"] != "rt-test-1001" {
		t.Fatalf("the old secret = %+v, %v, %v", back, ok, err)
	}
}

// A secret sealed with another secret is an error, never an empty value that
// a caller might mistake for one that was never set.
func TestASecretSealedWithAnotherSecretIsAnError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "quotapulse.db")
	s, err := Open(path, secret.FromPassphrase("first"))
	must(t, err)
	must(t, s.SetSecret(ctx, "oauth", map[string]string{"refresh_token": "rt-test-1001"}))
	must(t, s.Close())

	s, err = Open(path, secret.FromPassphrase("second"))
	must(t, err)
	defer s.Close()
	var got map[string]string
	if ok, err := s.Secret(ctx, "oauth", &got); ok || !errors.Is(err, secret.ErrUnreadable) {
		t.Fatalf("opened with another secret: %+v, %v, %v", got, ok, err)
	}
}

func TestSettingsWithoutFXReadAsNoRatesAndDamagedOnesAreAnError(t *testing.T) {
	s := open(t)
	// Settings written before FX existed carry no map; the reader wants one.
	must(t, s.SetState(ctx, settingsKey, `{"timezone": "UTC", "fx": null}`))
	got, err := s.Settings(ctx)
	must(t, err)
	if got.FX == nil || len(got.FX) != 0 || got.Timezone != "UTC" || got.SampleSeconds != 1800 {
		t.Fatalf("settings = %+v", got)
	}
	// Settings that are not JSON are an error, not silently the defaults.
	must(t, s.SetState(ctx, settingsKey, `{"timezone": `))
	if _, err := s.Settings(ctx); err == nil {
		t.Fatal("damaged settings read as the defaults")
	}
}

func TestScheduleAccountMovesTheNextSample(t *testing.T) {
	s := open(t)
	a := newAccount(t, s, "DeepSeek")
	_, err := s.SaveOutcome(ctx, a.ID, Outcome{At: t0, NextAt: t0.Add(6 * time.Hour), Samples: []provider.Sample{sample("balance", 1)}})
	must(t, err)
	if due, _ := s.DueAccounts(ctx, t0.Add(time.Hour)); len(due) != 0 {
		t.Fatalf("sampled just now, and due: %+v", due)
	}
	// "Sample now" is nothing more than the next sample time moved to now.
	must(t, s.ScheduleAccount(ctx, a.ID, t0.Add(time.Minute)))
	due, err := s.DueAccounts(ctx, t0.Add(time.Minute))
	must(t, err)
	if len(due) != 1 || due[0].ID != a.ID || due[0].NextAt == nil || !due[0].NextAt.Equal(t0.Add(time.Minute)) || due[0].Status != core.StatusOK {
		t.Fatalf("due = %+v", due)
	}
	if err := s.ScheduleAccount(ctx, "acc_missing", t0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("schedule a missing account: %v", err)
	}
}

func TestTwoAccountsCannotShareANameEvenAfterARename(t *testing.T) {
	s := open(t)
	newAccount(t, s, "DeepSeek")
	b := newAccount(t, s, "Moonshot")
	b.Name = "DEEPSEEK"
	if err := s.UpdateAccount(ctx, b, t0); !errors.Is(err, ErrConflict) {
		t.Fatalf("renamed onto a taken name: %v", err)
	}
	if back, _ := s.Account(ctx, b.ID); back.Name != "Moonshot" {
		t.Fatalf("the rename was kept: %+v", back)
	}
}

func TestASampleWithoutANameIsShownUnderItsKey(t *testing.T) {
	s := open(t)
	a := newAccount(t, s, "DeepSeek")
	meters, err := s.SaveOutcome(ctx, a.ID, Outcome{At: t0, NextAt: t0, Language: "zh", Samples: []provider.Sample{
		{Key: "cache_hit_rate", Kind: core.Counter, Unit: "%", Value: 0.4},
	}})
	must(t, err)
	if len(meters) != 1 || meters[0].Name != "cache_hit_rate" || meters[0].Sort != 0 {
		t.Fatalf("meters = %+v", meters)
	}
}

func TestDeleteMeterRemovesTheHistoryAndRefusesWhatIsNotThere(t *testing.T) {
	s := open(t)
	m := pushed(t, s, "gone")
	must(t, s.Record(ctx, &m, core.Reading{At: t0, Value: 1}, nil))
	// An incident about it is history, and stays: the log still reads after
	// the meter is gone.
	about := incident("inc_gone", m.ID, core.IncidentLevel, "", t0)
	must(t, s.SaveIncident(ctx, about))

	must(t, s.DeleteMeter(ctx, m.ID))
	if _, err := s.Meter(ctx, m.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the meter is still there: %v", err)
	}
	if n, _ := s.ReadingCount(ctx, m.ID); n != 0 {
		t.Fatalf("the history outlived its meter: %d rows", n)
	}
	if got, err := s.Incident(ctx, about.ID); err != nil || got.Title != "DeepSeek" {
		t.Fatalf("the incident was dropped with its meter: %+v, %v", got, err)
	}
	if err := s.DeleteMeter(ctx, m.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete: %v", err)
	}
	if all, _ := s.Meters(ctx); len(all) != 0 {
		t.Fatalf("meters = %+v", all)
	}
}

func TestImportedReadingsFoldLikeLiveOnes(t *testing.T) {
	s := open(t)
	m := pushed(t, s, "imported")
	at := func(h int) time.Time { return t0.Add(time.Duration(h) * time.Hour) }
	var readings []core.Reading
	for h := 0; h < 5; h++ {
		readings = append(readings, core.Reading{At: at(h), Value: 100})
	}
	readings = append(readings, core.Reading{At: at(5), Value: 90},
		core.Reading{At: at(6), Value: 40, Limit: core.Ptr(50.0), ResetsAt: core.Ptr(at(24))})
	must(t, s.ImportReadings(ctx, &m, readings))
	got := rows(t, s, m.ID)
	if len(got) != 4 || !got[0].At.Equal(at(0)) || !got[1].At.Equal(at(4)) || got[1].Value != 100 || !got[2].At.Equal(at(5)) || !got[3].At.Equal(at(6)) {
		t.Fatalf("imported rows = %+v", got)
	}
	// The meter ends at the last reading, as if it had been sampled live.
	stored, _ := s.Meter(ctx, m.ID)
	if *stored.Value != 40 || *stored.Limit != 50 || !stored.ResetsAt.Equal(at(24)) || !stored.SampledAt.Equal(at(6)) {
		t.Fatalf("meter = %+v", stored)
	}
	if *m.Value != 40 || !m.SampledAt.Equal(at(6)) {
		t.Fatalf("the meter in hand = %+v", m)
	}
}

func TestAChannelSealedWithAnotherSecretIsFlaggedNotFatal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "quotapulse.db")
	s, err := Open(path, secret.FromPassphrase("first"))
	must(t, err)
	c := core.Channel{Name: "Telegram", Type: "telegram", Config: map[string]string{"bot_token": "t", "chat_id": "1"}, Enabled: true}
	must(t, s.CreateChannel(ctx, &c, t0))
	n, err := s.SealedValues(ctx)
	must(t, err)
	if n != 1 {
		t.Fatalf("sealed values = %d, want the one channel", n)
	}
	must(t, s.Close())

	// Read back under another key: listed, flagged, with nothing in it.
	s, err = Open(path, secret.FromPassphrase("second"))
	must(t, err)
	defer s.Close()
	channels, err := s.Channels(ctx)
	must(t, err)
	if len(channels) != 1 || !channels[0].Unreadable || len(channels[0].Config) != 0 {
		t.Fatalf("channels = %+v", channels)
	}
}

func TestChannelsAreListedByNameAndEditedAsAWhole(t *testing.T) {
	s := open(t)
	zulip := core.Channel{Name: "Zulip", Type: "zulip", Config: map[string]string{"url": "https://hook.example/0001"}, Enabled: true}
	telegram := core.Channel{Name: "Telegram", Type: "telegram", Config: map[string]string{}}
	must(t, s.CreateChannel(ctx, &zulip, t0))
	must(t, s.CreateChannel(ctx, &telegram, t0))
	list, err := s.Channels(ctx)
	must(t, err)
	if len(list) != 2 || list[0].ID != telegram.ID || list[1].ID != zulip.ID {
		t.Fatalf("channels = %+v", list)
	}
	// A channel with no topics lists with an empty list, not nil.
	if list[0].Topics == nil || len(list[0].Topics) != 0 {
		t.Fatalf("topics = %v", list[0].Topics)
	}

	telegram.Name, telegram.Topics = "Telegram admins", []string{core.TopicSystem}
	telegram.Config, telegram.MinSeverity, telegram.Enabled = map[string]string{"chat_id": "-100"}, core.Critical, false
	must(t, s.UpdateChannel(ctx, telegram, t0.Add(time.Hour)))
	back, err := s.Channel(ctx, telegram.ID)
	must(t, err)
	if back.Name != "Telegram admins" || back.Config["chat_id"] != "-100" || len(back.Topics) != 1 || back.Topics[0] != core.TopicSystem || back.MinSeverity != core.Critical || back.Enabled {
		t.Fatalf("updated = %+v", back)
	}
	if !back.CreatedAt.Equal(t0) || !back.UpdatedAt.Equal(t0.Add(time.Hour)) {
		t.Fatalf("timestamps = %s, %s", back.CreatedAt, back.UpdatedAt)
	}
	// The name stays unique whatever the case, and a missing channel is not
	// found rather than silently unchanged.
	zulip.Name = "TELEGRAM ADMINS"
	if err := s.UpdateChannel(ctx, zulip, t0); !errors.Is(err, ErrConflict) {
		t.Fatalf("two channels with one name: %v", err)
	}
	if err := s.UpdateChannel(ctx, core.Channel{ID: "chn_missing", Config: map[string]string{}}, t0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("update a missing channel: %v", err)
	}
	if err := s.DeleteChannel(ctx, "chn_missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete a missing channel: %v", err)
	}
}

func TestTheDeliveryLogFiltersByChannelAndKnowsWhatIsNotThere(t *testing.T) {
	s := open(t)
	enqueue := func(channel string) core.Delivery {
		t.Helper()
		d := core.Delivery{IncidentID: "inc_1", Event: core.EventOpened, ChannelID: channel, Message: []byte(`{}`), NotBefore: t0, CreatedAt: t0}
		must(t, s.Enqueue(ctx, &d))
		return d
	}
	enqueue("chn_a")
	b := enqueue("chn_b")
	a2 := enqueue("chn_a")

	byChannel, err := s.Deliveries(ctx, DeliveryFilter{ChannelID: "chn_a"})
	must(t, err)
	if len(byChannel) != 2 || byChannel[0].ID != a2.ID {
		t.Fatalf("by channel = %+v", byChannel)
	}
	both, _ := s.Deliveries(ctx, DeliveryFilter{IncidentID: "inc_1", ChannelID: "chn_b", BeforeID: b.ID + 1})
	if len(both) != 1 || both[0].ID != b.ID {
		t.Fatalf("every filter at once = %+v", both)
	}
	if err := s.SaveDelivery(ctx, core.Delivery{ID: 999}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("saving a delivery that is not there: %v", err)
	}
}

// A backup carries key hashes, never plaintext: restoring one must leave
// every key an agent already holds working.
func TestARestoredAgentAuthenticatesFromItsHashAlone(t *testing.T) {
	source := open(t)
	tok := core.Agent{Name: "hermes", Scopes: []string{core.ScopeRead, core.ScopeIngest}, ExpiresAt: core.Ptr(t0.Add(24 * time.Hour)), Enabled: true}
	plaintext, err := source.CreateAgent(ctx, &tok, t0)
	must(t, err)
	hashes, err := source.AgentHashes(ctx)
	must(t, err)
	if len(hashes) != 1 || hashes[tok.ID] != secret.HashToken(plaintext) {
		t.Fatalf("hashes = %v", hashes)
	}

	target := open(t)
	if empty, err := target.AgentHashes(ctx); err != nil || len(empty) != 0 {
		t.Fatalf("hashes of a fresh install = %v, %v", empty, err)
	}
	var restored core.Agent
	restored.Name, restored.Scopes, restored.ExpiresAt, restored.Enabled = tok.Name, tok.Scopes, tok.ExpiresAt, true
	must(t, target.RestoreAgent(ctx, &restored, hashes[tok.ID], tok.Prefix, t0))
	if restored.ID == "" || restored.ID == tok.ID || restored.Prefix != tok.Prefix || !restored.CreatedAt.Equal(t0) {
		t.Fatalf("restored = %+v", restored)
	}
	got, ok := target.Authenticate(ctx, plaintext, t0.Add(time.Hour))
	if !ok || got.ID != restored.ID || got.Name != "hermes" || got.Prefix != tok.Prefix || !got.Allows(core.ScopeIngest) || !got.ExpiresAt.Equal(*tok.ExpiresAt) {
		t.Fatalf("the restored token authenticated = %+v, %v", got, ok)
	}
	if _, ok := target.Authenticate(ctx, plaintext, t0.Add(24*time.Hour)); ok {
		t.Fatal("the restored token lost its expiry")
	}
	// Hashes and names are each unique, whatever is restored twice.
	if err := target.RestoreAgent(ctx, &core.Agent{Name: "again"}, hashes[tok.ID], tok.Prefix, t0); !errors.Is(err, ErrConflict) {
		t.Fatalf("the same hash twice: %v", err)
	}
	if err := target.RestoreAgent(ctx, &core.Agent{Name: "HERMES"}, secret.HashToken("qp_other"), "qp_oth…", t0); !errors.Is(err, ErrConflict) {
		t.Fatalf("the same name twice: %v", err)
	}
}

// An agent made with no scopes is kept and lists with an empty list, and
// allows nothing: forgetting to say is not "everything".
func TestAnAgentMadeWithNoScopesGrantsNothing(t *testing.T) {
	s := open(t)
	plaintext, err := s.CreateAgent(ctx, &core.Agent{Name: "nobody", Enabled: true}, t0)
	must(t, err)
	got, ok := s.Authenticate(ctx, plaintext, t0)
	if !ok || got.Scopes == nil || len(got.Scopes) != 0 || got.Allows(core.ScopeRead) {
		t.Fatalf("authenticated = %+v, %v", got, ok)
	}
	list, err := s.Agents(ctx)
	must(t, err)
	if len(list) != 1 || list[0].Scopes == nil || len(list[0].Scopes) != 0 || list[0].Propose == nil {
		t.Fatalf("agents = %+v", list)
	}
}

// An incident may be saved without any data; it reads back with an empty
// map, never null.
func TestAnIncidentSavedWithoutDataReadsBackWithAnEmptyMap(t *testing.T) {
	s := open(t)
	i := incident("inc_plain", "mtr_a", core.IncidentLevel, "", t0)
	i.Data = nil
	must(t, s.SaveIncident(ctx, i))
	got, err := s.Incident(ctx, i.ID)
	must(t, err)
	if got.Data == nil || len(got.Data) != 0 || got.Title != "DeepSeek" {
		t.Fatalf("data = %v", got.Data)
	}
}

// mustJSON is for values the program built itself. One that cannot be
// encoded is a programming error, and fails loudly before anything is stored.
func TestAValueThatCannotBeJSONPanicsWithItsType(t *testing.T) {
	defer func() {
		r, ok := recover().(string)
		if !ok || !strings.Contains(r, "chan int") {
			t.Fatalf("panic = %v", r)
		}
	}()
	mustJSON(make(chan int))
}

func TestABackupCannotReplaceADirectoryOrLandWhereThereIsNone(t *testing.T) {
	s := open(t)
	dir := filepath.Join(t.TempDir(), "backup.db")
	must(t, os.Mkdir(dir, 0o700))
	keep := filepath.Join(dir, "keep")
	must(t, os.WriteFile(keep, nil, 0o600))
	if err := s.Backup(ctx, dir); err == nil {
		t.Fatal("a backup replaced a directory")
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatal("the directory was touched")
	}
	if err := s.Backup(ctx, filepath.Join(t.TempDir(), "missing", "backup.db")); err == nil {
		t.Fatal("a backup landed in a directory that is not there")
	}
}

// Every loader says ErrNotFound for what is not there. A zero value would
// read as something real, with an empty ID to act on.
func TestLoadingWhatIsNotThereIsNotFound(t *testing.T) {
	s := open(t)
	for _, call := range []struct {
		name string
		run  func() error
	}{
		{"Account", func() error { _, err := s.Account(ctx, "acc_missing"); return err }},
		{"AccountByName", func() error { _, err := s.AccountByName(ctx, "Nobody"); return err }},
		{"Meter", func() error { _, err := s.Meter(ctx, "mtr_missing"); return err }},
		{"PushedMeter", func() error { _, err := s.PushedMeter(ctx, "key"); return err }},
		{"MeterByKey", func() error { _, err := s.MeterByKey(ctx, "acc_missing", "key"); return err }},
		{"Reminder", func() error { _, err := s.Reminder(ctx, "rem_missing"); return err }},
		{"Incident", func() error { _, err := s.Incident(ctx, "inc_missing"); return err }},
		{"Channel", func() error { _, err := s.Channel(ctx, "chn_missing"); return err }},
		{"Delivery", func() error { _, err := s.Delivery(ctx, 1); return err }},
		{"CustomProvider", func() error { _, err := s.CustomProvider(ctx, "missing"); return err }},
	} {
		if err := call.run(); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s of what is not there: %v", call.name, err)
		}
	}
}
