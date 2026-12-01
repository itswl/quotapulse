// Package mcp is QuotaPulse's door for AI agents: the Model Context Protocol
// over streamable HTTP.
//
// It holds no tools of its own. Every operation in the catalog (internal/ops)
// is a tool here, named, described and annotated as the catalog has it, and
// a call goes through the same dispatcher as the dashboard's: the same
// grants, the same transaction, the same log. An agent is offered what its
// grants allow; a tool it may only propose says so, and calling it asks the
// person. The skill — how to work QuotaPulse as an agent — is served beside
// the tools.
package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/itswl/quotapulse/internal/api"
	"github.com/itswl/quotapulse/internal/buildinfo"
	"github.com/itswl/quotapulse/internal/core"
	"github.com/itswl/quotapulse/internal/ops"
)

const instructions = `QuotaPulse watches what runs out (meters: prepaid balances, quotas that reset, running totals of spend) and what comes due (dates: renewals, birthdays, expiries). You work it beside a person, who sees what you do and why.

Start with "whoami": it says what you may do directly and what only by proposal, and whether you answer first for new incidents. "inbox" is what is yours to handle; "attention" is the state of things; "changes" with wait sleeps until something happens, and is the way to wait for work.
To handle an incident: "get_incident" shows its timeline and what you can do about it. Act, then "acknowledge" it with a reason saying what you did — or, when you cannot or should not finish it, "hand_over" to the person with a note: they are told at once. "note_incident" leaves word for whoever looks next.
Every change takes a reason: it is written to the log the person reads. A change that only touches QuotaPulse takes dry_run: true to rehearse it — it runs, reports what it would change and which incidents it would open, and is undone. A change you may only propose becomes a proposal the person approves or rejects; its outcome arrives in your inbox and in changes.
Before a large job on a metered API, call "list_meters" and read headroom for the account you intend to use; prefer one that says "ok".
Amounts are in each meter's own unit — a currency code, "%", or a label such as "calls". Never add amounts across different units.
Times are RFC 3339 in UTC; dates are YYYY-MM-DD in the person's time zone, which every result names.
The "quotapulse" skill carries the whole workflow: load it before anything that is not a single call. A client with the Skills extension lists it; any client can read skill://quotapulse/SKILL.md, and the references under skill://quotapulse/, as resources.`

// Handler serves MCP over streamable HTTP. It expects to be mounted behind
// the API's key check, which puts the calling agent in the request's
// context; the tools offered are decided from its grants.
//
// A request may name its language as the HTTP API's requests do, with
// ?lang=zh or an X-QuotaPulse-Lang header: what the tools then say in words
// is written in it. A client that asks for nothing is answered in English.
func Handler(o *ops.Ops, log *slog.Logger) http.Handler {
	if log == nil {
		log = slog.Default()
	}
	protocol := protocolLogger(log)
	return sdk.NewStreamableHTTPHandler(func(r *http.Request) *sdk.Server {
		p, ok := ops.PrincipalOf(r.Context())
		if !ok {
			// Unreachable behind the key check; offer nothing rather than
			// everything if it is ever mounted without one.
			p = ops.Principal{Actor: core.Actor{Kind: core.ActorAgent, ID: "anonymous", Name: "anonymous"}, Agent: &core.Agent{}}
		}
		p.Actor.Via = core.ViaMCP
		lang := api.LanguageOf(r)
		if lang == "" {
			lang = "en"
		}
		return newServer(o, p, lang, log, protocol)
	}, &sdk.StreamableHTTPOptions{
		// Stateless: every request stands alone, so any replica — or a
		// restart — can answer it.
		Stateless: true, JSONResponse: true, Logger: protocol,
		// The SDK refuses requests that arrive on loopback with a foreign
		// Host header, to protect unauthenticated local servers from DNS
		// rebinding. This endpoint only accepts a bearer key — nothing a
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

func newServer(o *ops.Ops, p ops.Principal, lang string, log, protocol *slog.Logger) *sdk.Server {
	options := &sdk.ServerOptions{Instructions: instructions, Logger: protocol}
	// The skill goes with reading: it is guidance for the tools, and an
	// agent that cannot read cannot use it either. An extension has to be
	// declared before the server exists, so the skill is loaded first.
	var skill *servedSkill
	if p.Allows(core.ScopeRead) {
		var err error
		if skill, err = loadSkill(); err != nil {
			log.Error("the skill is not offered", "error", err)
		}
	}
	if skill != nil {
		options.Capabilities = &sdk.ServerCapabilities{}
		skill.declare(options.Capabilities)
	}
	server := sdk.NewServer(&sdk.Implementation{Name: "quotapulse", Title: "QuotaPulse", Version: buildinfo.Version}, options)
	if skill != nil {
		if err := skill.serve(server); err != nil {
			log.Error("the skill is not offered", "error", err)
		}
	}
	for _, op := range o.For(p) {
		server.AddTool(ToolOf(op, p.GrantFor(op)), handler(o, op, p, lang, log))
	}
	return server
}

// ToolOf is an operation as an MCP tool, for a caller with a grant.
func ToolOf(op *ops.Op, grant ops.Grant) *sdk.Tool {
	no := false
	description := op.Summary
	if grant == ops.ByProposal {
		description += " You may only propose this: calling it asks the person, and nothing changes until they approve."
	}
	annotations := &sdk.ToolAnnotations{
		Title: op.Title, ReadOnlyHint: !op.Writes(), IdempotentHint: op.Idempotent, OpenWorldHint: &no,
	}
	if op.Writes() {
		destroys := op.Effect == ops.Destroys
		annotations.DestructiveHint = &destroys
	}
	tool := &sdk.Tool{Name: op.Name, Title: op.Title, Description: description, InputSchema: op.InputSchema(), Annotations: annotations}
	if schema := op.OutputSchema(); schema != nil {
		tool.OutputSchema = schema
	}
	return tool
}

// handler calls an operation for a tool call. A refusal comes back as a tool
// error carrying the reason and what to do instead — something the model
// reads and acts on — never as a protocol failure.
func handler(o *ops.Ops, op *ops.Op, p ops.Principal, lang string, log *slog.Logger) sdk.ToolHandler {
	return func(ctx context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		started := time.Now()
		var input json.RawMessage
		if req.Params != nil {
			input = req.Params.Arguments
		}
		result, err := o.Do(ctx, p, op.Name, input, ops.Options{Lang: lang})
		log.Info("mcp tool call", "caller", p.Actor.Name, "tool", op.Name,
			"duration_ms", time.Since(started).Milliseconds(), "ok", err == nil, "outcome", result.Outcome)
		if err != nil {
			e := ops.AsError(err, log)
			return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: refusal(e)}}}, nil
		}
		raw, err := json.Marshal(result.Output)
		if err != nil {
			return nil, fmt.Errorf("encoding the answer: %w", err)
		}
		return &sdk.CallToolResult{
			Content:           []sdk.Content{&sdk.TextContent{Text: string(raw)}},
			StructuredContent: json.RawMessage(raw),
		}, nil
	}
}

// refusal is an error as the model reads it: what went wrong, what to do,
// and the candidates when a name was ambiguous.
func refusal(e *ops.Error) string {
	var b strings.Builder
	b.WriteString(e.Message)
	if e.Hint != "" {
		b.WriteString(". ")
		b.WriteString(e.Hint)
	}
	if len(e.Matches) > 0 {
		b.WriteString(". Candidates:")
		for _, m := range e.Matches {
			fmt.Fprintf(&b, " %s (%s);", m.Name, m.ID)
		}
	}
	return b.String()
}
