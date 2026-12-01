// Package ops is QuotaPulse's one interface: every thing anyone can ask of
// it or do to it is an operation, defined here once — its name, what it is
// for, the input it takes and the answer it gives, the scope it needs, what
// it does to the world, whether it can be rehearsed.
//
// Everything else is a door onto this catalog. An agent calls the operations
// as MCP tools (internal/mcp), or over HTTP at /api/v1/ops/{name}, or from
// the command line; the dashboard's routes (internal/api) are named after the
// operations they carry out and pass through the same dispatcher. So the two
// kinds of user — the person at the dashboard and the agents beside them —
// are given the same capabilities by construction, and every change either
// makes is checked, carried out and written to the log the same way:
//
//   - Grants. A person may do everything. An agent holds scopes directly, or
//     by proposal only: a call it may only propose becomes a proposal the
//     person approves or rejects.
//   - One transaction. A change that only touches the database runs in a
//     transaction, and so can be rehearsed: dry_run runs it for real and
//     rolls it back, reporting what it would have changed.
//   - The log. A change is written down with who made it, through which
//     door, why, and what it changed, field by field.
package ops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"sort"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/itswl/quotapulse/internal/core"
	"github.com/itswl/quotapulse/internal/engine"
	"github.com/itswl/quotapulse/internal/i18n"
	"github.com/itswl/quotapulse/internal/runtime"
)

// Effect is what an operation does to the world.
type Effect string

const (
	// Reads changes nothing.
	Reads Effect = "read"
	// Changes changes something that can be changed back.
	Changes Effect = "change"
	// Destroys removes something for good.
	Destroys Effect = "destroy"
)

// Audience is who may call an operation, whatever their scopes.
type Audience string

const (
	Anyone Audience = ""
	// PeopleOnly is for what the person decides: approving an agent's
	// proposal is not something another agent can do for them.
	PeopleOnly Audience = "people"
	// AgentsOnly is for what only makes sense for an agent: proposing,
	// withdrawing its own proposal.
	AgentsOnly Audience = "agents"
)

// Op is one operation.
type Op struct {
	Name string
	// Title is the operation in a few words, in English and Chinese.
	Title, TitleZH string
	// Summary says what it does and when to use it, for an agent choosing
	// a tool and a person reading the reference.
	Summary string
	// Group gathers related operations in the reference.
	Group  string
	Scope  string
	Effect Effect
	// Idempotent: calling it twice with the same input is the same as once.
	Idempotent bool
	// Atomic: it only touches the database, so it runs in one transaction
	// and can be rehearsed. False for anything that reaches outside —
	// sending a message, reading a provider, writing a file.
	Atomic   bool
	Audience Audience
	// Event is the log entry a successful call writes; empty for reads and
	// for what is too frequent to log, such as reported readings.
	Event string
	// Keys: it hands out or takes in what lets a caller act as an agent — a
	// new key, a bundle's agents. It is never proposed, because a proposal
	// and what it answered are read by every agent, and the key would reach
	// the one that asked: it needs its scope held directly.
	Keys bool

	in, out    reflect.Type
	inSchema   *jsonschema.Schema
	outSchema  *jsonschema.Schema
	inResolved *jsonschema.Resolved
	handle     func(context.Context, *Call, json.RawMessage) (any, error)
}

// Writes reports whether the operation changes anything.
func (op *Op) Writes() bool { return op.Effect != Reads }

// Rehearsable reports whether dry_run can run it.
func (op *Op) Rehearsable() bool { return op.Writes() && op.Atomic }

// Proposable reports whether an agent can ask the person for it.
func (op *Op) Proposable() bool {
	return op.Writes() && !op.Keys && op.Audience != PeopleOnly && op.Name != "propose"
}

// InputSchema is the JSON Schema of the input, common fields included.
func (op *Op) InputSchema() *jsonschema.Schema { return op.inSchema }

// OutputSchema is the JSON Schema of the answer, for an operation that only
// reads; a change answers in more than one shape — done, rehearsed, or
// proposed — so it has none.
func (op *Op) OutputSchema() *jsonschema.Schema { return op.outSchema }

// Fields every change takes, besides its own.
const (
	fieldReason = "reason"
	fieldDryRun = "dry_run"
)

// ---------- who is calling ----------

// Grant is how a principal may call an operation.
type Grant string

const (
	// Direct: the call is carried out.
	Direct Grant = "direct"
	// ByProposal: the call becomes a proposal for the person to decide.
	ByProposal Grant = "proposal"
	// Denied: not at all.
	Denied Grant = ""
)

// Principal is who a call acts as.
type Principal struct {
	Actor core.Actor
	// Agent is the agent behind an agent's call; nil for the person.
	Agent *core.Agent
}

// Person is the owner, through a door.
func Person(via string) Principal { return Principal{Actor: core.Owner(via)} }

// AgentPrincipal is an agent, through a door.
func AgentPrincipal(a core.Agent, via string) Principal {
	return Principal{Actor: a.Actor(via), Agent: &a}
}

// IsPerson reports whether the principal is the person.
func (p Principal) IsPerson() bool { return p.Agent == nil }

// Allows reports whether the principal holds a scope directly.
func (p Principal) Allows(scope string) bool { return p.Agent == nil || p.Agent.Allows(scope) }

// GrantFor says how the principal may call an operation.
func (p Principal) GrantFor(op *Op) Grant {
	switch {
	case op.Audience == PeopleOnly && !p.IsPerson(), op.Audience == AgentsOnly && p.IsPerson():
		return Denied
	case p.Allows(op.Scope):
		return Direct
	case op.Proposable() && p.Agent.MayPropose(op.Scope):
		return ByProposal
	}
	return Denied
}

type principalKey struct{}

// WithPrincipal says who a request acts as. The HTTP layer sets it once it
// has checked the key or the session; MCP and the operations endpoint read it.
func WithPrincipal(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, principalKey{}, p)
}

// PrincipalOf is who a request acts as, and whether anyone was established.
func PrincipalOf(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(principalKey{}).(Principal)
	return p, ok
}

// ---------- a call ----------

// Call is one call of an operation: who makes it, in what language, why,
// and what the log entry it leaves will say.
type Call struct {
	Principal Principal
	Actor     core.Actor
	// Lang is what the answer's words are written in: en or zh.
	Lang   string
	Reason string
	DryRun bool
	// Approved is the proposal being carried out, when this call is the
	// person's approval of an agent's change.
	Approved *core.Proposal

	op      *Op
	subject subjectRef
	inc     string
	data    map[string]any
	// quiet leaves the call out of the log: nothing changed after all.
	quiet bool
}

// subjectRef is what a call was about.
type subjectRef struct {
	Type, ID, Name string
}

func (r subjectRef) zero() bool { return r.Type == "" }

// About names what the call is about, for the log and for the before and
// after of what changed.
func (c *Call) About(typ, id, name string) { c.subject = subjectRef{Type: typ, ID: id, Name: name} }

// AboutIncident ties the call to an incident: its log entry joins the
// incident's timeline, and it is about what the incident is about.
func (c *Call) AboutIncident(inc core.Incident) {
	c.inc = inc.ID
	c.About(core.SubjectIncident, inc.ID, inc.Title)
	c.Note("incident", map[string]any{
		"kind": inc.Kind, "reason": inc.Reason, "severity": string(inc.Severity), "facts": inc.Data,
		"subject_type": inc.SubjectType, "subject_id": inc.SubjectID,
	})
}

// Note adds a fact to the log entry.
func (c *Call) Note(key string, value any) {
	if c.data == nil {
		c.data = map[string]any{}
	}
	c.data[key] = value
}

// Unchanged leaves the call out of the log: it turned out to change nothing.
func (c *Call) Unchanged() { c.quiet = true }

func (c *Call) l() i18n.Lang { return i18n.Of(c.Lang) }

// Op is the operation being called.
func (c *Call) Op() *Op { return c.op }

// ---------- errors ----------

// Error is a refusal an agent can act on: a stable code, a sentence for a
// person, and where there is one, a hint at what to do instead.
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Hint    string `json:"hint,omitempty"`
	// Scope names the scope that is missing, on forbidden.
	Scope string `json:"scope,omitempty"`
	// Matches are the candidates when a name was ambiguous.
	Matches []Match `json:"matches,omitempty"`
	Status  int     `json:"-"`
}

// Match is one candidate for an ambiguous name.
type Match struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func (e *Error) Error() string {
	if e.Hint != "" {
		return e.Message + " — " + e.Hint
	}
	return e.Message
}

// Codes.
const (
	CodeInvalid          = "invalid"
	CodeNotFound         = "not_found"
	CodeConflict         = "conflict"
	CodeForbidden        = "forbidden"
	CodeUnknown          = "unknown_operation"
	CodeAmbiguous        = "ambiguous"
	CodeNotRehearsable   = "not_rehearsable"
	CodeInternal         = "internal"
	CodeAlreadyDecided   = "already_decided"
	CodeProposalNotYours = "not_yours"
)

func invalidf(format string, args ...any) *Error {
	return &Error{Code: CodeInvalid, Message: fmt.Sprintf(format, args...), Status: 400}
}

func notFound(what, ref, hint string) *Error {
	return &Error{Code: CodeNotFound, Message: fmt.Sprintf("there is no %s %q", what, ref), Hint: hint, Status: 404}
}

// AsError turns whatever an operation returned into an Error. Failures the
// caller cannot fix are logged and answered without their details.
func AsError(err error, log *slog.Logger) *Error {
	var e *Error
	switch {
	case errors.As(err, &e):
		return e
	case engine.IsInvalid(err):
		return &Error{Code: CodeInvalid, Message: err.Error(), Status: 400}
	case errors.Is(err, engine.ErrNotFound):
		return &Error{Code: CodeNotFound, Message: "there is no such thing", Hint: "check the id or name", Status: 404}
	case errors.Is(err, engine.ErrConflict):
		return &Error{Code: CodeConflict, Message: "something with that name already exists", Status: 409}
	}
	if log != nil {
		log.Error("an operation failed", "error", err)
	}
	return &Error{Code: CodeInternal, Message: "QuotaPulse could not do that right now", Status: 500}
}

// ---------- the catalog ----------

// Ops is the catalog and the dispatcher that carries calls out.
type Ops struct {
	e      *engine.Engine
	log    *slog.Logger
	runner *runtime.Runner
	demo   bool
	byName map[string]*Op
	list   []*Op
}

// Option adds what a few operations need beyond the engine.
type Option func(*Ops)

// WithRunner gives get_system the state of the background loops and lets
// backup_now write a database backup.
func WithRunner(r *runtime.Runner) Option { return func(o *Ops) { o.runner = r } }

// WithDemo marks the instance as running on generated data.
func WithDemo(yes bool) Option { return func(o *Ops) { o.demo = yes } }

// New builds the catalog.
func New(e *engine.Engine, log *slog.Logger, opts ...Option) *Ops {
	if log == nil {
		log = slog.Default()
	}
	o := &Ops{e: e, log: log, byName: map[string]*Op{}}
	for _, opt := range opts {
		opt(o)
	}
	o.define()
	sort.SliceStable(o.list, func(i, j int) bool { return groupRank(o.list[i].Group) < groupRank(o.list[j].Group) })
	return o
}

// Engine is what the operations run on.
func (o *Ops) Engine() *engine.Engine { return o.e }

// Lookup finds an operation by name.
func (o *Ops) Lookup(name string) (*Op, bool) {
	op, ok := o.byName[name]
	return op, ok
}

// All lists every operation, grouped.
func (o *Ops) All() []*Op { return slices.Clone(o.list) }

// For lists what a principal may call, directly or by proposal.
func (o *Ops) For(p Principal) []*Op {
	var out []*Op
	for _, op := range o.list {
		if p.GrantFor(op) != Denied {
			out = append(out, op)
		}
	}
	return out
}

// Groups, in the order the reference shows them.
var groups = []string{"work", "incidents", "meters", "dates", "spend", "accounts", "notifications", "agents", "proposals", "settings", "system"}

func groupRank(g string) int {
	if i := slices.Index(groups, g); i >= 0 {
		return i
	}
	return len(groups)
}

var schemaOptions = &jsonschema.ForOptions{}

// define adds an operation to the catalog, with its handler typed.
func define[In, Out any](o *Ops, op Op, handle func(context.Context, *Call, In) (Out, error)) {
	if _, taken := o.byName[op.Name]; taken {
		panic("ops: " + op.Name + " is defined twice")
	}
	in, err := jsonschema.For[In](schemaOptions)
	if err != nil {
		panic(fmt.Sprintf("ops: %s: input schema: %v", op.Name, err))
	}
	if in.Type != "object" {
		panic("ops: " + op.Name + ": the input must be an object")
	}
	if in.Properties == nil {
		in.Properties = map[string]*jsonschema.Schema{}
	}
	if op.Effect != Reads {
		in.Properties[fieldReason] = &jsonschema.Schema{Type: "string",
			Description: "why you are doing this, in a sentence: it is written to the log, where the person reads it"}
		if op.Atomic {
			in.Properties[fieldDryRun] = &jsonschema.Schema{Type: "boolean",
				Description: "rehearse: run the change for real, report what it would change, and undo it"}
		}
	}
	resolved, err := in.Resolve(&jsonschema.ResolveOptions{ValidateDefaults: true})
	if err != nil {
		panic(fmt.Sprintf("ops: %s: input schema: %v", op.Name, err))
	}
	op.in, op.out = reflect.TypeFor[In](), reflect.TypeFor[Out]()
	op.inSchema, op.inResolved = in, resolved
	if op.Effect == Reads {
		if op.outSchema, err = jsonschema.For[Out](schemaOptions); err != nil {
			panic(fmt.Sprintf("ops: %s: output schema: %v", op.Name, err))
		}
	}
	op.handle = func(ctx context.Context, c *Call, raw json.RawMessage) (any, error) {
		var in In
		if err := decodeStrict(raw, &in); err != nil {
			return nil, err
		}
		return handle(ctx, c, in)
	}
	ptr := &op
	o.byName[op.Name] = ptr
	o.list = append(o.list, ptr)
}

// decodeStrict reads an input, refusing a field the operation does not
// know: a misspelt field is a mistake to report, not a setting to ignore.
func decodeStrict(raw json.RawMessage, v any) error {
	if len(raw) == 0 || string(raw) == "null" {
		raw = json.RawMessage("{}")
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return invalidf("the input does not fit: %s", strings.TrimPrefix(err.Error(), "json: "))
	}
	return nil
}
