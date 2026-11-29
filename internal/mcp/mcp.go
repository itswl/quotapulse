// Package mcp lets an AI agent use QuotaPulse the way a person does from the
// dashboard: ask what needs attention, check headroom before a large job,
// add and change dates — and, with an admin token, manage accounts, meters,
// channels, tokens, settings and backups.
//
// Every tool goes through the same engine calls as the dashboard, under the
// scopes of the token that was presented. The tools are shaped for reading
// by a model rather than around the database: an agent that calls
// `attention` first knows what matters, and one that calls `list_meters`
// before a large job knows which account can take it. There is nothing an
// agent can do here that the token's owner could not do with curl.
package mcp

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/itswl/quotapulse/internal/api"
	"github.com/itswl/quotapulse/internal/buildinfo"
	"github.com/itswl/quotapulse/internal/core"
	"github.com/itswl/quotapulse/internal/engine"
	"github.com/itswl/quotapulse/internal/runtime"
	"github.com/itswl/quotapulse/internal/store"
)

const instructions = `QuotaPulse watches things that run out (meters: prepaid balances, quotas that reset, running totals of spend) and things that come due (dates: renewals, birthdays, expiries).

Start with "attention": it lists what is open right now and what is coming up.
Before starting work that will consume a lot of an API or a plan, call "list_meters" and read "headroom" for the account you intend to use; prefer one that says "ok".
Amounts are in each meter's own unit — a currency code, "%", or a label such as "calls". Never add amounts across different units.
Times are RFC 3339 in UTC; dates are YYYY-MM-DD in the user's time zone, which every result names.
Tools that change something exist only if the token allows it. With an admin token there are also tools for accounts, meters, notification channels, tokens, settings, export and backup; one that deletes something says so in its description.
The "quotapulse" skill carries the workflow for longer tasks: load it before one that is not a single call. A client with the Skills extension lists it; any client can read skill://quotapulse/SKILL.md, and the references under skill://quotapulse/, as resources.`

var schemas = sdk.NewSchemaCache()

// Option adds what a few tools need beyond the engine.
type Option func(*tools)

// WithRunner gives get_system the state of the background loops and lets
// backup_now write a database backup. Without it both say they are not
// available here.
func WithRunner(r *runtime.Runner) Option {
	return func(t *tools) { t.runner = r }
}

// WithDemo marks the instance as running on generated data, which
// get_system reports.
func WithDemo(yes bool) Option {
	return func(t *tools) { t.demo = yes }
}

// Handler serves MCP over streamable HTTP. It expects to be mounted behind
// the API's token check: each request carries the scopes of its token, and
// the tools offered are decided from them.
//
// A request may name its language as the HTTP API's requests do, with
// ?lang=zh or an X-QuotaPulse-Lang header: what the tools then say in words
// — headlines, summaries, a rule in words — is written in it. A client that
// asks for nothing is answered in English.
func Handler(e *engine.Engine, log *slog.Logger, opts ...Option) http.Handler {
	if log == nil {
		log = slog.Default()
	}
	protocol := protocolLogger(log)
	return sdk.NewStreamableHTTPHandler(func(r *http.Request) *sdk.Server {
		name, allows := api.PrincipalScopes(r.Context())
		t := &tools{e: e, log: log, protocol: protocol, caller: name, allows: allows, lang: "en"}
		if asked := api.LanguageOf(r); asked != "" {
			t.lang = asked
		}
		for _, opt := range opts {
			opt(t)
		}
		return newServer(t)
	}, &sdk.StreamableHTTPOptions{
		// Stateless: every request stands alone, so any replica — or a
		// restart — can answer it.
		Stateless: true, JSONResponse: true, Logger: protocol,
		// The SDK refuses requests that arrive on loopback with a foreign
		// Host header, to protect unauthenticated local servers from DNS
		// rebinding. This endpoint only accepts a bearer token — nothing a
		// browser sends on its own — and that check would break the common
		// setup of a reverse proxy on the same machine.
		DisableLocalhostProtection: true,
	})
}

// protocolLogger is what the protocol library logs through. At Info it
// announces every session connecting and disconnecting, and here every
// request is a session of its own: three lines of log for one question from
// an agent. Its warnings are kept; the rest is shown only when debugging.
func protocolLogger(log *slog.Logger) *slog.Logger {
	if log.Enabled(context.Background(), slog.LevelDebug) {
		return log
	}
	return slog.New(atLeast{Handler: log.Handler(), level: slog.LevelWarn})
}

// atLeast drops records below a level.
type atLeast struct {
	slog.Handler
	level slog.Level
}

func (h atLeast) Enabled(ctx context.Context, level slog.Level) bool {
	return level >= h.level && h.Handler.Enabled(ctx, level)
}

func (h atLeast) WithAttrs(attrs []slog.Attr) slog.Handler {
	return atLeast{Handler: h.Handler.WithAttrs(attrs), level: h.level}
}

func (h atLeast) WithGroup(name string) slog.Handler {
	return atLeast{Handler: h.Handler.WithGroup(name), level: h.level}
}

type tools struct {
	e   *engine.Engine
	log *slog.Logger
	// protocol is the logger handed to the protocol library.
	protocol *slog.Logger
	caller   string
	allows   func(scope string) bool
	// runner runs the background loops; nil when there is none, which
	// leaves get_system without their state and backup_now unavailable.
	runner *runtime.Runner
	demo   bool
	// lang is what the request asked for, zh or en, in its query
	// (?lang=zh) or its X-QuotaPulse-Lang header. Everything a result says
	// in words is written in it; English when it asked for nothing.
	lang string
}

func newServer(t *tools) *sdk.Server {
	options := &sdk.ServerOptions{Instructions: instructions, Logger: t.protocol, SchemaCache: schemas}
	// The skill goes with the read tools: it is guidance for using them, and
	// a token that cannot read cannot use it either. An extension has to be
	// declared before the server exists, so the skill is loaded first.
	var skill *servedSkill
	if t.allows(core.ScopeRead) {
		var err error
		if skill, err = loadSkill(); err != nil {
			t.log.Error("the skill is not offered", "error", err)
		}
	}
	if skill != nil {
		options.Capabilities = &sdk.ServerCapabilities{}
		skill.declare(options.Capabilities)
	}
	server := sdk.NewServer(
		&sdk.Implementation{Name: "quotapulse", Title: "QuotaPulse", Version: buildinfo.Version},
		options,
	)
	if skill != nil {
		if err := skill.serve(server); err != nil {
			t.log.Error("the skill is not offered", "error", err)
		}
	}
	if t.allows(core.ScopeRead) {
		add(t, server, readOnly("attention", "What needs attention",
			"What is open right now and what is coming up. Call this first. Returns the overall status, every open incident with a plain-language headline, the dates inside the look-ahead window, and whether notifications are muted."),
			t.attention)
		add(t, server, readOnly("list_meters", "Meters and headroom",
			"Every balance, quota and spend counter with its current value, forecast and a one-word headroom verdict (ok, low, exhausted, unknown). Use it before a large job to pick an account that can take it."),
			t.listMeters)
		add(t, server, readOnly("get_meter", "One meter in detail",
			"A meter's forecast, rules, open incidents, recent daily spend and top-ups. Identify it by id, or by name as shown in list_meters."),
			t.getMeter)
		add(t, server, readOnly("list_dates", "Upcoming dates",
			"Renewals, birthdays, anniversaries and expiries, soonest first, with how many days are left and when they remind. Lunar dates are already converted."),
			t.listDates)
		add(t, server, readOnly("get_spend", "Spend for a month",
			"What the meters burned in a calendar month, converted to the base currency where a rate is known, day by day, with the month-end projection, the renewals that fall in the month and the totals of the months before."),
			t.getSpend)
		add(t, server, readOnly("list_activity", "Incident history",
			"Past and present incidents, newest first: what happened, when it opened and when it was resolved. Filter by state or by the thing it is about, and page back through a long history."),
			t.listActivity)
		add(t, server, readOnly("list_accounts", "Accounts",
			"The accounts that are read from their platforms: which provider, how often, whether the last read succeeded and why not, and the credential as the dashboard shows it, secrets masked."),
			t.listAccounts)
		add(t, server, readOnly("get_settings", "Settings",
			"The user's settings: time zone, language, base currency and exchange rates, how often accounts are read, reminder time, quiet hours, the digest, retention and more."),
			t.getSettings)
		add(t, server, readOnly("preview_date", "Where a rule lands",
			"Show where a date's rule would land, without saving anything: the next occurrence, the three after it and, for a lunar rule, the lunar date. Takes the same rule fields as add_date. Use it to check a rule before adding it."),
			t.previewDate)
		add(t, server, readOnly("list_deliveries", "Notification log",
			"The messages QuotaPulse sent, or tried to send, newest first: which incident, which channel, whether it went, and the error when it did not. This is where to look when someone was not notified."),
			t.listDeliveries)
		add(t, server, readOnly("list_channel_types", "Kinds of notification channel",
			"Every kind of channel that can be created, with the settings each one needs."),
			t.listChannelTypes)
		add(t, server, readOnly("list_providers", "Providers",
			"Every provider an account can be read through: the built-in catalog and the user's own definitions, with the credential fields each one needs."),
			t.listProviders)
	}
	if t.allows(core.ScopeAct) {
		add(t, server, changing("add_date", "Add a date",
			"Add a reminder for a renewal, birthday, anniversary, holiday, expiry or anything else with a date. Supports weekly, monthly, yearly and one-off dates, and the lunar calendar for monthly and yearly ones.", false),
			t.addDate)
		add(t, server, changing("update_date", "Change a date",
			"Change a date's title, kind, rule, reminder days, amount, group, notes or whether it is enabled. Send only what should change; everything else is left as it is.", false),
			t.updateDate)
		add(t, server, changing("complete_date", "Mark a date as done",
			"Mark the upcoming occurrence of a date as dealt with — paid, renewed, celebrated. Its reminders stop and it moves on to the next occurrence.", true),
			t.completeDate)
		add(t, server, changing("reopen_date", "Take back a done mark",
			"Take back the last \"done\" mark on a date, so the occurrence it covered is upcoming again.", true),
			t.reopenDate)
		add(t, server, changing("snooze_date", "Hold back a date's reminders",
			"Hold back a date's reminders until after a day. The date still shows as upcoming.", true),
			t.snoozeDate)
		add(t, server, changing("unsnooze_date", "Wake a date up",
			"Stop holding back a date's reminders.", true),
			t.unsnoozeDate)
		add(t, server, destructive("delete_date", "Delete a date",
			"Delete a date and its reminders for good. To silence it for a while, snooze it; to switch it off without losing it, disable it with update_date."),
			t.deleteDate)
		add(t, server, changing("mute_meter", "Mute a meter",
			"Hold back notifications about a meter until a moment. Its incidents keep opening and resolving.", true),
			t.muteMeter)
		add(t, server, changing("unmute_meter", "Unmute a meter",
			"Stop holding back a meter's notifications.", true),
			t.unmuteMeter)
		add(t, server, changing("acknowledge", "Acknowledge an incident",
			"Acknowledge an open incident: it stays open until its cause is gone, but stops repeating its notification.", true),
			t.acknowledge)
		add(t, server, changing("unacknowledge", "Take back an acknowledgement",
			"Take back an acknowledgement: the incident repeats its notification again.", true),
			t.unacknowledge)
		add(t, server, changing("sample_now", "Read accounts now",
			"Ask for a fresh reading of one account, or of all of them, instead of waiting for the schedule. The reading arrives within seconds; call list_meters again to see it.", true),
			t.sampleNow)
	}
	if t.allows(core.ScopeIngest) {
		add(t, server, changing("record_reading", "Report a reading",
			"Report the current value of something QuotaPulse cannot read itself: what a local tool has cost so far (kind counter), a balance or a quota. The first reading for a new meter must say its kind.", false),
			t.recordReading)
		add(t, server, changing("record_readings", "Report several readings",
			"Report up to 500 readings at once, each in the shape record_reading takes.", false),
			t.recordReadings)
	}
	if t.allows(core.ScopeAdmin) {
		addAdminTools(t, server)
	}
	return server
}

func readOnly(name, title, description string) *sdk.Tool {
	no := false
	return &sdk.Tool{Name: name, Title: title, Description: description, Annotations: &sdk.ToolAnnotations{
		Title: title, ReadOnlyHint: true, IdempotentHint: true, DestructiveHint: &no, OpenWorldHint: &no,
	}}
}

func changing(name, title, description string, idempotent bool) *sdk.Tool {
	no := false
	return &sdk.Tool{Name: name, Title: title, Description: description, Annotations: &sdk.ToolAnnotations{
		Title: title, IdempotentHint: idempotent, DestructiveHint: &no, OpenWorldHint: &no,
	}}
}

// destructive marks a tool that removes something for good, so a client can
// ask before calling it. Calling it a second time fails with \"no such
// thing\", so it is not idempotent either.
func destructive(name, title, description string) *sdk.Tool {
	yes, no := true, false
	return &sdk.Tool{Name: name, Title: title, Description: description, Annotations: &sdk.ToolAnnotations{
		Title: title, IdempotentHint: false, DestructiveHint: &yes, OpenWorldHint: &no,
	}}
}

// add registers a tool. A failure the caller can fix comes back as a tool
// error with the engine's own sentence; anything else is logged and reported
// without its details.
func add[In, Out any](t *tools, server *sdk.Server, tool *sdk.Tool, handle func(context.Context, In) (Out, error)) {
	sdk.AddTool(server, tool, func(ctx context.Context, _ *sdk.CallToolRequest, in In) (*sdk.CallToolResult, Out, error) {
		started := time.Now()
		out, err := handle(ctx, in)
		t.log.Info("mcp tool call", "caller", t.caller, "tool", tool.Name,
			"duration_ms", time.Since(started).Milliseconds(), "ok", err == nil)
		switch {
		case err == nil:
			return nil, out, nil
		case engine.IsInvalid(err):
			return nil, out, err
		case errors.Is(err, store.ErrNotFound):
			return nil, out, errors.New("there is no such thing; check the id or name")
		default:
			t.log.Error("mcp tool failed", "tool", tool.Name, "error", err)
			return nil, out, errors.New("QuotaPulse could not answer that right now")
		}
	})
}
