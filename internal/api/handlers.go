package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/itswl/quotapulse/internal/bundle"
	"github.com/itswl/quotapulse/internal/core"
	"github.com/itswl/quotapulse/internal/engine"
	"github.com/itswl/quotapulse/internal/notify"
	"github.com/itswl/quotapulse/internal/ops"
	"github.com/itswl/quotapulse/internal/provider"
	"github.com/itswl/quotapulse/internal/recur"
	"github.com/itswl/quotapulse/internal/store"
)

// list wraps a slice, so every list endpoint answers {"items": [...]} and
// can grow fields — a cursor, a total — without breaking anyone.
func list[T any](items []T) map[string]any {
	if items == nil {
		items = []T{}
	}
	return map[string]any{"items": items}
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "version": s.Version})
}

// handleReady says whether QuotaPulse is doing its job, not merely running:
// the database answers and the background loops are turning.
func (s *Server) handleReady(w http.ResponseWriter, r *http.Request) {
	if _, err := s.Engine.Store().Stats(r.Context()); err != nil {
		fail(w, http.StatusServiceUnavailable, "database", "the database is not answering")
		return
	}
	if s.Runner != nil {
		if ok, why := s.Runner.Healthy(time.Now()); !ok {
			fail(w, http.StatusServiceUnavailable, "stalled", why)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ready", "version": s.Version})
}

func (s *Server) handleOverview(w http.ResponseWriter, r *http.Request) {
	overview, err := s.Engine.Overview(r.Context(), language(r))
	if err != nil {
		s.failWith(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, overview)
}

// ---------- accounts ----------

func (s *Server) handleAccounts(w http.ResponseWriter, r *http.Request) {
	accounts, err := s.Engine.Accounts(r.Context(), language(r))
	if err != nil {
		s.failWith(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, list(accounts))
}

func (s *Server) handleAccount(w http.ResponseWriter, r *http.Request) {
	account, err := s.Engine.AccountView(r.Context(), r.PathValue("id"), language(r))
	if err != nil {
		s.failWith(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, account)
}

func (s *Server) handleCreateAccount(w http.ResponseWriter, r *http.Request) {
	var in engine.AccountInput
	if !decode(w, r, &in) {
		return
	}
	s.change(w, r, "add_account", http.StatusCreated, func(ctx context.Context, c *ops.Call) (any, error) {
		account, err := s.Engine.CreateAccount(ctx, in, language(r))
		if err == nil {
			c.About(core.SubjectAccount, account.ID, account.Name)
		}
		return account, err
	})
}

func (s *Server) handleUpdateAccount(w http.ResponseWriter, r *http.Request) {
	var in engine.AccountInput
	if !decode(w, r, &in) {
		return
	}
	s.change(w, r, "update_account", http.StatusOK, func(ctx context.Context, c *ops.Call) (any, error) {
		account, err := s.Engine.UpdateAccount(ctx, r.PathValue("id"), in, language(r))
		if err == nil {
			c.About(core.SubjectAccount, account.ID, account.Name)
		}
		return account, err
	})
}

func (s *Server) handleDeleteAccount(w http.ResponseWriter, r *http.Request) {
	s.change(w, r, "delete_account", 0, func(ctx context.Context, c *ops.Call) (any, error) {
		account, err := s.Engine.AccountView(ctx, r.PathValue("id"), language(r))
		if err != nil {
			return nil, err
		}
		c.About(core.SubjectAccount, account.ID, account.Name)
		return nil, s.Engine.DeleteAccount(ctx, account.ID)
	})
}

func (s *Server) handleTestAccount(w http.ResponseWriter, r *http.Request) {
	var in engine.TestInput
	if !decode(w, r, &in) {
		return
	}
	s.change(w, r, "test_account", http.StatusOK, func(ctx context.Context, c *ops.Call) (any, error) {
		return s.Engine.TestAccount(ctx, in)
	})
}

// handleSample asks for a fresh sample of one account, or of all of them.
// It answers at once; the result arrives on the event stream.
func (s *Server) handleSample(w http.ResponseWriter, r *http.Request) {
	s.change(w, r, "sample_now", http.StatusAccepted, func(ctx context.Context, c *ops.Call) (any, error) {
		return map[string]any{"requested": true}, s.Engine.RequestSample(ctx, r.PathValue("id"))
	})
}

// ---------- meters ----------

func (s *Server) handleMeters(w http.ResponseWriter, r *http.Request) {
	meters, err := s.Engine.Meters(r.Context(), language(r))
	if err != nil {
		s.failWith(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, list(meters))
}

func (s *Server) handleMeter(w http.ResponseWriter, r *http.Request) {
	meter, err := s.Engine.MeterView(r.Context(), r.PathValue("id"), language(r))
	if err != nil {
		s.failWith(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, meter)
}

func (s *Server) handleUpdateMeter(w http.ResponseWriter, r *http.Request) {
	var in engine.MeterInput
	if !decode(w, r, &in) {
		return
	}
	s.change(w, r, "update_meter", http.StatusOK, func(ctx context.Context, c *ops.Call) (any, error) {
		meter, err := s.Engine.UpdateMeter(ctx, r.PathValue("id"), in, language(r))
		if err == nil {
			c.About(core.SubjectMeter, meter.ID, meter.Display)
		}
		return meter, err
	})
}

func (s *Server) handleDeleteMeter(w http.ResponseWriter, r *http.Request) {
	s.change(w, r, "delete_meter", 0, func(ctx context.Context, c *ops.Call) (any, error) {
		meter, err := s.Engine.MeterView(ctx, r.PathValue("id"), language(r))
		if err != nil {
			return nil, err
		}
		c.About(core.SubjectMeter, meter.ID, meter.Display)
		return nil, s.Engine.DeleteMeter(ctx, meter.ID)
	})
}

func (s *Server) handleSeries(w http.ResponseWriter, r *http.Request) {
	rangeName := r.URL.Query().Get("range")
	if rangeName == "" {
		rangeName = "30d"
	}
	series, err := s.Engine.Series(r.Context(), r.PathValue("id"), rangeName, language(r))
	if err != nil {
		s.failWith(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, series)
}

func (s *Server) handleMute(w http.ResponseWriter, r *http.Request) {
	var until *time.Time
	if r.Method == http.MethodPut {
		var body struct {
			Until *time.Time `json:"until"`
		}
		if !decode(w, r, &body) {
			return
		}
		if body.Until == nil {
			fail(w, http.StatusBadRequest, "invalid", "until is required")
			return
		}
		until = body.Until
	}
	op := "mute_meter"
	if until == nil {
		op = "unmute_meter"
	}
	s.change(w, r, op, http.StatusOK, func(ctx context.Context, c *ops.Call) (any, error) {
		meter, err := s.Engine.MuteMeter(ctx, r.PathValue("id"), until, language(r))
		if err == nil {
			c.About(core.SubjectMeter, meter.ID, meter.Display)
		}
		return meter, err
	})
}

// handleIngest takes readings pushed from outside: one object, or
// {"readings": [...]} for several.
func (s *Server) handleIngest(w http.ResponseWriter, r *http.Request) {
	var body struct {
		engine.Push
		Readings []engine.Push `json:"readings"`
	}
	if !decode(w, r, &body) {
		return
	}
	pushes := body.Readings
	if len(pushes) == 0 && body.Meter != "" {
		pushes = []engine.Push{body.Push}
	}
	s.change(w, r, "record_readings", http.StatusOK, func(ctx context.Context, c *ops.Call) (any, error) {
		meters, err := s.Engine.Ingest(ctx, pushes)
		if err != nil {
			return nil, err
		}
		return map[string]any{"accepted": len(pushes), "meters": meters}, nil
	})
}

// ---------- reminders ----------

func (s *Server) handleReminders(w http.ResponseWriter, r *http.Request) {
	reminders, err := s.Engine.Reminders(r.Context(), language(r))
	if err != nil {
		s.failWith(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, list(reminders))
}

func (s *Server) handleReminder(w http.ResponseWriter, r *http.Request) {
	reminder, err := s.Engine.ReminderView(r.Context(), r.PathValue("id"), language(r))
	if err != nil {
		s.failWith(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, reminder)
}

func (s *Server) handleCreateReminder(w http.ResponseWriter, r *http.Request) {
	var in engine.ReminderInput
	if !decode(w, r, &in) {
		return
	}
	s.change(w, r, "add_date", http.StatusCreated, func(ctx context.Context, c *ops.Call) (any, error) {
		reminder, err := s.Engine.CreateReminder(ctx, in, language(r))
		if err == nil {
			c.About(core.SubjectReminder, reminder.ID, reminder.Title)
		}
		return reminder, err
	})
}

func (s *Server) handleUpdateReminder(w http.ResponseWriter, r *http.Request) {
	var in engine.ReminderInput
	if !decode(w, r, &in) {
		return
	}
	s.change(w, r, "update_date", http.StatusOK, func(ctx context.Context, c *ops.Call) (any, error) {
		reminder, err := s.Engine.UpdateReminder(ctx, r.PathValue("id"), in, language(r))
		if err == nil {
			c.About(core.SubjectReminder, reminder.ID, reminder.Title)
		}
		return reminder, err
	})
}

func (s *Server) handleDeleteReminder(w http.ResponseWriter, r *http.Request) {
	s.change(w, r, "delete_date", 0, func(ctx context.Context, c *ops.Call) (any, error) {
		reminder, err := s.Engine.ReminderView(ctx, r.PathValue("id"), language(r))
		if err != nil {
			return nil, err
		}
		c.About(core.SubjectReminder, reminder.ID, reminder.Title)
		return nil, s.Engine.DeleteReminder(ctx, reminder.ID)
	})
}

func (s *Server) handlePreviewReminder(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Rule recur.Rule `json:"rule"`
	}
	if !decode(w, r, &body) {
		return
	}
	preview, err := s.Engine.PreviewRule(r.Context(), body.Rule, language(r))
	if err != nil {
		s.failWith(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, preview)
}

func (s *Server) handleReminderDone(w http.ResponseWriter, r *http.Request) {
	change, op := s.Engine.CompleteReminder, "complete_date"
	if r.Method == http.MethodDelete {
		change, op = s.Engine.ReopenReminder, "reopen_date"
	}
	s.change(w, r, op, http.StatusOK, func(ctx context.Context, c *ops.Call) (any, error) {
		reminder, err := change(ctx, r.PathValue("id"), language(r))
		if err == nil {
			c.About(core.SubjectReminder, reminder.ID, reminder.Title)
		}
		return reminder, err
	})
}

func (s *Server) handleReminderSnooze(w http.ResponseWriter, r *http.Request) {
	var until *recur.Date
	if r.Method == http.MethodPut {
		var body struct {
			Until *recur.Date `json:"until"`
		}
		if !decode(w, r, &body) {
			return
		}
		if body.Until == nil || body.Until.IsZero() {
			fail(w, http.StatusBadRequest, "invalid", "until is required, as YYYY-MM-DD")
			return
		}
		until = body.Until
	}
	op := "snooze_date"
	if until == nil {
		op = "unsnooze_date"
	}
	s.change(w, r, op, http.StatusOK, func(ctx context.Context, c *ops.Call) (any, error) {
		reminder, err := s.Engine.SnoozeReminder(ctx, r.PathValue("id"), until, language(r))
		if err == nil {
			c.About(core.SubjectReminder, reminder.ID, reminder.Title)
		}
		return reminder, err
	})
}

// ---------- incidents, deliveries, spend ----------

func queryLimit(r *http.Request) int {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	return limit
}

func (s *Server) handleIncidents(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	filter := store.IncidentFilter{
		State: query.Get("state"), SubjectType: query.Get("subject_type"), SubjectID: query.Get("subject_id"),
		Limit: queryLimit(r),
	}
	if filter.State != "" && filter.State != core.StateOpen && filter.State != core.StateResolved {
		fail(w, http.StatusBadRequest, "invalid", "state must be open or resolved")
		return
	}
	if before := query.Get("before"); before != "" {
		at, err := time.Parse(time.RFC3339, before)
		if err != nil {
			fail(w, http.StatusBadRequest, "invalid", "before must be an RFC 3339 time")
			return
		}
		filter.Before = at
	}
	incidents, err := s.Engine.Incidents(r.Context(), filter, language(r))
	if err != nil {
		s.failWith(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, list(incidents))
}

func (s *Server) handleAck(w http.ResponseWriter, r *http.Request) {
	op := "acknowledge"
	if r.Method != http.MethodPost {
		op = "unacknowledge"
	}
	s.change(w, r, op, http.StatusOK, func(ctx context.Context, c *ops.Call) (any, error) {
		incident, err := s.Engine.Store().Incident(ctx, r.PathValue("id"))
		if err != nil {
			return nil, err
		}
		c.AboutIncident(incident)
		if incident, err = s.Engine.Ack(ctx, incident.ID, r.Method == http.MethodPost, c.Actor); err != nil {
			return nil, err
		}
		// Answer with the incident as every list shows it, story included.
		return s.Engine.IncidentView(ctx, incident, language(r))
	})
}

func (s *Server) handleDeliveries(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	filter := store.DeliveryFilter{IncidentID: query.Get("incident"), ChannelID: query.Get("channel"), Limit: queryLimit(r)}
	if before := query.Get("before"); before != "" {
		id, err := strconv.ParseInt(before, 10, 64)
		if err != nil {
			fail(w, http.StatusBadRequest, "invalid", "before must be a delivery id")
			return
		}
		filter.BeforeID = id
	}
	deliveries, err := s.Engine.Deliveries(r.Context(), filter)
	if err != nil {
		s.failWith(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, list(deliveries))
}

func (s *Server) handleRetryDelivery(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		fail(w, http.StatusNotFound, "not_found", "there is no such thing")
		return
	}
	s.change(w, r, "retry_delivery", http.StatusOK, func(ctx context.Context, c *ops.Call) (any, error) {
		delivery, err := s.Engine.RetryDelivery(ctx, id)
		if err == nil {
			c.About(core.SubjectChannel, delivery.ChannelID, delivery.Channel)
		}
		return delivery, err
	})
}

func (s *Server) handleSpend(w http.ResponseWriter, r *http.Request) {
	spend, err := s.Engine.Spend(r.Context(), r.URL.Query().Get("month"), language(r))
	if err != nil {
		s.failWith(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, spend)
}

// ---------- providers ----------

func (s *Server) handleProviders(w http.ResponseWriter, r *http.Request) {
	definitions, err := s.Engine.Definitions(r.Context())
	if err != nil {
		s.failWith(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, list(definitions))
}

func (s *Server) handleSaveProvider(w http.ResponseWriter, r *http.Request) {
	var def provider.Definition
	if !decode(w, r, &def) {
		return
	}
	def.ID = r.PathValue("id")
	s.change(w, r, "save_provider", http.StatusOK, func(ctx context.Context, c *ops.Call) (any, error) {
		c.About(core.SubjectProvider, def.ID, def.Name)
		return s.Engine.SaveProvider(ctx, def)
	})
}

func (s *Server) handleDeleteProvider(w http.ResponseWriter, r *http.Request) {
	s.change(w, r, "delete_provider", 0, func(ctx context.Context, c *ops.Call) (any, error) {
		c.About(core.SubjectProvider, r.PathValue("id"), r.PathValue("id"))
		return nil, s.Engine.DeleteProvider(ctx, r.PathValue("id"))
	})
}

// ---------- channels ----------

func (s *Server) handleChannelTypes(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, list(notify.Types()))
}

func (s *Server) handleChannels(w http.ResponseWriter, r *http.Request) {
	channels, err := s.Engine.Channels(r.Context(), language(r))
	if err != nil {
		s.failWith(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, list(channels))
}

func (s *Server) handleCreateChannel(w http.ResponseWriter, r *http.Request) {
	var in engine.ChannelInput
	if !decode(w, r, &in) {
		return
	}
	s.change(w, r, "add_channel", http.StatusCreated, func(ctx context.Context, c *ops.Call) (any, error) {
		channel, err := s.Engine.CreateChannel(ctx, in, language(r))
		if err == nil {
			c.About(core.SubjectChannel, channel.ID, channel.Name)
		}
		return channel, err
	})
}

func (s *Server) handleUpdateChannel(w http.ResponseWriter, r *http.Request) {
	var in engine.ChannelInput
	if !decode(w, r, &in) {
		return
	}
	s.change(w, r, "update_channel", http.StatusOK, func(ctx context.Context, c *ops.Call) (any, error) {
		channel, err := s.Engine.UpdateChannel(ctx, r.PathValue("id"), in, language(r))
		if err == nil {
			c.About(core.SubjectChannel, channel.ID, channel.Name)
		}
		return channel, err
	})
}

func (s *Server) handleDeleteChannel(w http.ResponseWriter, r *http.Request) {
	s.change(w, r, "delete_channel", 0, func(ctx context.Context, c *ops.Call) (any, error) {
		channel, err := s.Engine.Store().Channel(ctx, r.PathValue("id"))
		if err != nil {
			return nil, err
		}
		c.About(core.SubjectChannel, channel.ID, channel.Name)
		return nil, s.Engine.DeleteChannel(ctx, channel.ID)
	})
}

// handleTestChannel sends a test message and answers with what the platform
// said. A refusal is the answer, not a server error: 200 with ok false.
func (s *Server) handleTestChannel(w http.ResponseWriter, r *http.Request) {
	s.change(w, r, "test_channel", http.StatusOK, func(ctx context.Context, c *ops.Call) (any, error) {
		channel, err := s.Engine.Store().Channel(ctx, r.PathValue("id"))
		if err != nil {
			return nil, err
		}
		c.About(core.SubjectChannel, channel.ID, channel.Name)
		switch err := s.Engine.TestChannel(ctx, channel.ID); {
		case err == nil:
			return map[string]any{"ok": true}, nil
		case engine.IsInvalid(err):
			return map[string]any{"ok": false, "error": err.Error()}, nil
		default:
			return nil, err
		}
	})
}

// handlePushKey returns what a browser needs in order to subscribe.
func (s *Server) handlePushKey(w http.ResponseWriter, r *http.Request) {
	key, err := s.Engine.PushKey(r.Context())
	if err != nil {
		s.failWith(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"public_key": key})
}

// handlePushSubscribe turns a browser's push subscription into a channel.
func (s *Server) handlePushSubscribe(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name         string                  `json:"name"`
		Subscription engine.PushSubscription `json:"subscription"`
	}
	if !decode(w, r, &body) {
		return
	}
	// A browser that turns notifications on is a channel being added, and
	// the log says so.
	s.change(w, r, "add_channel", http.StatusOK, func(ctx context.Context, c *ops.Call) (any, error) {
		channel, err := s.Engine.SubscribePush(ctx, body.Name, body.Subscription, language(r))
		if err == nil {
			c.About(core.SubjectChannel, channel.ID, channel.Name)
		}
		return channel, err
	})
}

// ---------- settings and system ----------

func (s *Server) handleSettings(w http.ResponseWriter, r *http.Request) {
	settings, err := s.Engine.Settings(r.Context())
	if err != nil {
		s.failWith(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, settings)
}

// handleUpdateSettings applies a partial update: the body is laid over the
// current settings, so a form can send only what it changed.
func (s *Server) handleUpdateSettings(w http.ResponseWriter, r *http.Request) {
	settings, err := s.Engine.Settings(r.Context())
	if err != nil {
		s.failWith(w, r, err)
		return
	}
	// FX is replaced as a whole when sent: laying a map over a map could
	// never remove a rate.
	var probe struct {
		FX map[string]float64 `json:"fx"`
	}
	raw, ok := readBody(w, r)
	if !ok {
		return
	}
	if json.Unmarshal(raw, &probe) == nil && probe.FX != nil {
		settings.FX = nil
	}
	if !decodeBytes(w, raw, &settings) {
		return
	}
	s.change(w, r, "update_settings", http.StatusOK, func(ctx context.Context, c *ops.Call) (any, error) {
		c.About(core.SubjectSettings, "", "settings")
		return s.Engine.UpdateSettings(ctx, settings)
	})
}

func (s *Server) handleDigest(w http.ResponseWriter, r *http.Request) {
	s.change(w, r, "send_digest", http.StatusAccepted, func(ctx context.Context, c *ops.Call) (any, error) {
		c.About(core.SubjectSystem, "", "digest")
		return map[string]any{"queued": true}, s.Engine.SendDigest(ctx)
	})
}

func (s *Server) handleSystem(w http.ResponseWriter, r *http.Request) {
	stats, err := s.Engine.Store().Stats(r.Context())
	if err != nil {
		s.failWith(w, r, err)
		return
	}
	out := map[string]any{
		"version": s.Version, "demo": s.Demo, "muted": s.Engine.Muted(),
		"now": s.Engine.Now().UTC(), "stats": stats, "jobs": []any{},
	}
	if s.Runner != nil {
		out["jobs"] = s.Runner.Jobs()
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleBackup(w http.ResponseWriter, r *http.Request) {
	if s.Runner == nil {
		fail(w, http.StatusBadRequest, "invalid", "backups are not available here")
		return
	}
	s.change(w, r, "backup_now", http.StatusOK, func(ctx context.Context, c *ops.Call) (any, error) {
		c.About(core.SubjectSystem, "", "backup")
		path, err := s.Runner.Backup(ctx)
		if err != nil {
			return nil, err
		}
		return map[string]any{"path": path}, nil
	})
}

func (s *Server) handleExport(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	exported, err := bundle.Export(r.Context(), s.Engine, bundle.ExportOptions{
		Secrets: query.Get("secrets") == "1", History: query.Get("history") != "0",
		Source: "quotapulse " + s.Version,
	})
	if err != nil {
		s.failWith(w, r, err)
		return
	}
	name := "quotapulse-" + s.Engine.Now().UTC().Format("20060102") + ".json"
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	writeJSON(w, http.StatusOK, exported)
}

func (s *Server) handleImport(w http.ResponseWriter, r *http.Request) {
	raw, ok := readBodyLimited(w, r, maxImportBody)
	if !ok {
		return
	}
	parsed, err := bundle.Parse(raw)
	if err != nil {
		fail(w, http.StatusBadRequest, "invalid", err.Error())
		return
	}
	s.change(w, r, "import_bundle", http.StatusOK, func(ctx context.Context, c *ops.Call) (any, error) {
		c.About(core.SubjectSystem, "", "import")
		report, err := bundle.Import(ctx, s.Engine, parsed, bundle.ImportOptions{Settings: r.URL.Query().Get("settings") == "1"})
		if err != nil {
			return nil, err
		}
		c.Note("created", report.Created)
		return report, nil
	})
}
