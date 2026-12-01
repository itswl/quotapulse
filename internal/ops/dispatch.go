package ops

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"

	"github.com/itswl/quotapulse/internal/core"
	"github.com/itswl/quotapulse/internal/i18n"
	"github.com/itswl/quotapulse/internal/store"
)

// Options are what a door passes along with a call.
type Options struct {
	// Lang is the language the answer is written in; the settings' when
	// empty.
	Lang string
	// IdempotencyKey makes a retried change answer what the first one did,
	// without doing it twice. Kept for a day.
	IdempotencyKey string
}

// Outcomes of a call.
const (
	Done      = "done"
	Rehearsed = "rehearsed"
	Proposed  = "proposed"
)

// Result is what a call answered.
type Result struct {
	// Outcome is done (a read, or a change carried out), rehearsed or
	// proposed.
	Outcome string
	// Output is the operation's own answer when done; a Rehearsal when
	// rehearsed; a ProposedOut when proposed.
	Output any
}

// Change is one field a change changed.
type Change struct {
	Field  string `json:"field"`
	Before any    `json:"before"`
	After  any    `json:"after"`
}

// Rehearsal is what a dry run reports: the change was made and undone.
type Rehearsal struct {
	DryRun bool `json:"dry_run" jsonschema:"always true: nothing was changed"`
	// Would says what the change would do, in a sentence.
	Would   string   `json:"would"`
	Created bool     `json:"created,omitempty" jsonschema:"the change would make something new"`
	Removed bool     `json:"removed,omitempty" jsonschema:"the change would remove something for good"`
	Changes []Change `json:"changes" jsonschema:"each field it would change, before and after"`
	// Events are the log entries it would write: itself, and what it would
	// set off — an incident opening because a threshold moved.
	Events []Entry `json:"events"`
	// Output is what the call would have answered.
	Output any `json:"output,omitempty"`
}

// Do carries out one call of an operation by name, as principal p, with
// the raw JSON input a door received.
func (o *Ops) Do(ctx context.Context, p Principal, name string, raw json.RawMessage, opts Options) (Result, error) {
	op, ok := o.byName[name]
	if !ok {
		return Result{}, o.unknown(name)
	}
	grant := p.GrantFor(op)
	if grant == Denied {
		return Result{}, forbidden(p, op)
	}
	reason, dryRun, input, err := o.parse(op, raw)
	if err != nil {
		return Result{}, err
	}
	c, err := o.newCall(ctx, p, op, opts.Lang)
	if err != nil {
		return Result{}, err
	}
	c.Reason, c.DryRun = reason, dryRun

	switch {
	case !op.Writes():
		out, err := op.handle(ctx, c, input)
		return Result{Outcome: Done, Output: out}, err
	case dryRun:
		// A rehearsal changes nothing, so anyone who may ask for a change
		// may rehearse it — and it never makes a proposal by itself.
		out, err := o.rehearse(ctx, c, op, input)
		return Result{Outcome: Rehearsed, Output: out}, err
	case grant == ByProposal:
		out, err := o.propose(ctx, c, op, input, opts.IdempotencyKey)
		return Result{Outcome: Proposed, Output: out}, err
	}
	out, err := o.carryOut(ctx, c, opts.IdempotencyKey, func(ctx context.Context) (any, error) {
		return op.handle(ctx, c, input)
	})
	return Result{Outcome: Done, Output: out}, err
}

// Run carries out a change under an operation's name with a handler of the
// caller's own: the dashboard's routes, which take and give their own shapes,
// go through it so that their changes are checked, carried out and logged
// exactly as the operation would be. The principal must hold the scope
// directly; proposing and rehearsing are what the operation itself is for.
func (o *Ops) Run(ctx context.Context, p Principal, name string, opts Options,
	fn func(ctx context.Context, c *Call) (any, error)) (any, error) {
	op, ok := o.byName[name]
	if !ok {
		return nil, o.unknown(name)
	}
	switch p.GrantFor(op) {
	case Denied:
		return nil, forbidden(p, op)
	case ByProposal:
		err := forbidden(p, op)
		err.Hint = fmt.Sprintf("you may only propose this: call the operation %s through MCP or POST /api/v1/ops/%s, and the person decides", op.Name, op.Name)
		return nil, err
	}
	c, err := o.newCall(ctx, p, op, opts.Lang)
	if err != nil {
		return nil, err
	}
	if !op.Writes() {
		return fn(ctx, c)
	}
	return o.carryOut(ctx, c, opts.IdempotencyKey, func(ctx context.Context) (any, error) { return fn(ctx, c) })
}

func (o *Ops) newCall(ctx context.Context, p Principal, op *Op, lang string) (*Call, error) {
	if lang != "zh" && lang != "en" {
		settings, err := o.e.Settings(ctx)
		if err != nil {
			return nil, err
		}
		lang = settings.Language
	}
	return &Call{Principal: p, Actor: p.Actor, Lang: lang, op: op}, nil
}

// parse checks an input against the operation's schema and takes the
// common fields out of it.
func (o *Ops) parse(op *Op, raw json.RawMessage) (reason string, dryRun bool, input json.RawMessage, err error) {
	if len(raw) == 0 || string(raw) == "null" {
		raw = json.RawMessage("{}")
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		return "", false, nil, invalidf("the input must be a JSON object")
	}
	if err := op.inResolved.Validate(fields); err != nil {
		return "", false, nil, invalidf("the input does not fit: %s", strings.TrimPrefix(err.Error(), "validating root: "))
	}
	if op.Writes() {
		if r, ok := fields[fieldReason].(string); ok {
			reason = strings.TrimSpace(r)
		}
		dryRun, _ = fields[fieldDryRun].(bool)
		delete(fields, fieldReason)
		delete(fields, fieldDryRun)
	}
	if len([]rune(reason)) > 1000 {
		return "", false, nil, invalidf("reason is longer than 1000 characters")
	}
	input, _ = json.Marshal(fields)
	return reason, dryRun, input, nil
}

// carryOut makes a change for real: in one transaction when the operation
// only touches the database, with its log entry, and — given a key —
// answering a retry with what the first call answered.
func (o *Ops) carryOut(ctx context.Context, c *Call, key string, fn func(context.Context) (any, error)) (any, error) {
	var out any
	replayed := false
	body := func(ctx context.Context) error {
		if key != "" {
			replay, ok, err := o.e.Store().Idempotent(ctx, c.Actor.ID, key, o.e.Now())
			if err != nil {
				return err
			}
			if ok {
				if replay.Op != c.op.Name {
					return &Error{Code: CodeConflict, Status: 409,
						Message: fmt.Sprintf("this idempotency key was used for %s, not %s", replay.Op, c.op.Name)}
				}
				out, replayed = replay.Response, true
				if string(replay.Response) == "null" { // a change that answered nothing
					out = nil
				}
				return nil
			}
		}
		var err error
		if out, err = fn(ctx); err != nil {
			return err
		}
		if _, err := o.write(ctx, c); err != nil {
			return err
		}
		if key != "" {
			raw, err := json.Marshal(out)
			if err != nil {
				return err
			}
			return o.e.Store().RememberIdempotent(ctx, c.Actor.ID, key, store.Replay{Op: c.op.Name, Status: 200, Response: raw}, o.e.Now())
		}
		return nil
	}
	var err error
	if c.op.Atomic {
		err = o.e.Atomic(ctx, body)
	} else {
		err = body(ctx)
	}
	if replayed {
		return out, nil
	}
	return out, err
}

// write puts a call's entry in the log, with what it changed, and returns
// the changes.
func (o *Ops) write(ctx context.Context, c *Call) ([]Change, error) {
	var changes []Change
	created, removed := false, false
	if c.op.Atomic && !c.subject.zero() {
		changes, created, removed = o.diffOf(ctx, c)
	}
	if c.op.Event == "" || c.quiet {
		return changes, nil
	}
	data := map[string]any{"op": c.op.Name}
	for k, v := range c.data {
		data[k] = v
	}
	switch {
	case created:
		data["created"] = true
	case removed:
		data["removed"] = true
	case len(changes) > 0:
		data["changes"] = trimChanges(changes)
	}
	if c.Approved != nil {
		data["proposal"] = c.Approved.ID
		data["approved"] = true
	}
	_, err := o.e.Record(ctx, core.Event{
		Type: c.op.Event, Actor: c.Actor, SubjectType: c.subject.Type, SubjectID: c.subject.ID,
		SubjectName: c.subject.Name, IncidentID: c.inc, Note: c.Reason, Data: data,
	})
	return changes, err
}

// trimChanges keeps a log entry readable: the first changes, and values cut
// short.
func trimChanges(changes []Change) []Change {
	out := make([]Change, 0, min(len(changes), 20))
	for i, ch := range changes {
		if i == 20 {
			break
		}
		out = append(out, Change{Field: ch.Field, Before: short(ch.Before), After: short(ch.After)})
	}
	return out
}

func short(v any) any {
	raw, err := json.Marshal(v)
	if err != nil || len(raw) <= 240 {
		return v
	}
	return string(raw[:237]) + "…"
}

// changes compares what the call is about before the transaction — read
// from outside it, which still sees the committed state — with what it is
// now, inside.
func (o *Ops) diffOf(ctx context.Context, c *Call) (changes []Change, created, removed bool) {
	before, hadBefore := o.subjectView(store.Outside(ctx), c, c.subject)
	after, hasAfter := o.subjectView(ctx, c, c.subject)
	switch {
	case !hadBefore && hasAfter:
		return nil, true, false
	case hadBefore && !hasAfter:
		return nil, false, true
	case !hadBefore:
		return nil, false, false
	}
	return diff(before, after), false, false
}

// ignored are fields that move by themselves: the moment a view was made.
var ignored = map[string]bool{"now": true, "updated_at": true, "last_seen_at": true, "cursor": true}

// diff lists the fields that differ between two views, nested objects by
// dotted path and lists whole.
func diff(before, after map[string]any) []Change {
	a, b := map[string]any{}, map[string]any{}
	flatten("", before, a)
	flatten("", after, b)
	keys := map[string]bool{}
	for k := range a {
		keys[k] = true
	}
	for k := range b {
		keys[k] = true
	}
	var out []Change
	for k := range keys {
		if ignored[k[strings.LastIndex(k, ".")+1:]] {
			continue
		}
		if !reflect.DeepEqual(a[k], b[k]) {
			out = append(out, Change{Field: k, Before: a[k], After: b[k]})
		}
	}
	// What was changed first, then what followed from it by itself.
	sort.Slice(out, func(i, j int) bool {
		if a, b := derived[leaf(out[i].Field)], derived[leaf(out[j].Field)]; a != b {
			return b
		}
		return out[i].Field < out[j].Field
	})
	return out
}

// derived are fields worked out from others: a change shows them after
// what it changed.
var derived = map[string]bool{
	"status": true, "headroom": true, "summary": true, "state": true, "next": true, "days": true, "following": true,
	"lunar": true, "ordinal": true, "monthly_amount": true, "effective_runway_days": true, "effective_anomaly": true,
	"account_status": true, "rule": true, "acknowledged": true,
}

func leaf(field string) string { return field[strings.LastIndex(field, ".")+1:] }

func flatten(prefix string, m map[string]any, out map[string]any) {
	for k, v := range m {
		key := k
		if prefix != "" {
			key = prefix + "." + k
		}
		if nested, ok := v.(map[string]any); ok && len(nested) > 0 {
			flatten(key, nested, out)
			continue
		}
		out[key] = v
	}
}

// asMap is a value as the JSON object it encodes to.
func asMap(v any) map[string]any {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return nil
	}
	return m
}

// ---------- rehearsing ----------

// rehearse runs a change for real inside a transaction, looks at what it
// did, and rolls it back.
func (o *Ops) rehearse(ctx context.Context, c *Call, op *Op, input json.RawMessage) (Rehearsal, error) {
	if !op.Rehearsable() {
		return Rehearsal{}, &Error{Code: CodeNotRehearsable, Status: 400,
			Message: op.Name + " cannot be rehearsed: it reaches outside QuotaPulse (a provider, a channel or a file), so it can only be done for real"}
	}
	c.DryRun = true
	out := Rehearsal{DryRun: true, Changes: []Change{}, Events: []Entry{}}
	err := o.e.Rehearse(ctx, func(ctx context.Context) error {
		start, err := o.e.LastEventID(ctx)
		if err != nil {
			return err
		}
		answer, err := op.handle(ctx, c, input)
		if err != nil {
			return err
		}
		out.Output = answer
		changes, err := o.write(ctx, c)
		if err != nil {
			return err
		}
		if changes != nil {
			out.Changes = changes
		}
		out.Created, out.Removed = o.createdOrRemoved(ctx, c)
		events, err := o.e.Events(ctx, store.EventFilter{Forward: true, After: start, Limit: 100})
		if err != nil {
			return err
		}
		out.Events, err = o.entries(ctx, c, events)
		return err
	})
	if err != nil {
		return Rehearsal{}, err
	}
	out.Would = would(c, out)
	return out, nil
}

func (o *Ops) createdOrRemoved(ctx context.Context, c *Call) (bool, bool) {
	if c.subject.zero() {
		return false, false
	}
	_, before := o.subjectView(store.Outside(ctx), c, c.subject)
	_, after := o.subjectView(ctx, c, c.subject)
	return !before && after, before && !after
}

// would says what a rehearsed change would do, in a sentence.
func would(c *Call, r Rehearsal) string {
	l := c.l()
	what := c.subject.Name
	if what == "" {
		what = l.Pick(c.op.Title, c.op.TitleZH)
	}
	var s string
	switch {
	case r.Created:
		s = l.Pick("Would add "+what, "将新增「"+what+"」")
	case r.Removed:
		s = l.Pick("Would remove "+what+" for good", "将永久删除「"+what+"」")
	case len(r.Changes) == 0 && !viewable[c.subject.Type]:
		// Nothing to compare — an import touches everything at once — so
		// its own answer has to say what it would do.
		s = l.Pick("Would "+lowerFirst(c.op.Title)+": what it would do is in output", "将"+c.op.TitleZH+"：具体见 output")
	case len(r.Changes) == 0:
		s = l.Pick("Would change nothing on "+what, "「"+what+"」不会有任何变化")
	case c.subject.Type == core.SubjectSettings:
		s = l.Pick("Would change "+count(len(r.Changes), "setting", "settings"), fmt.Sprintf("将修改 %d 项设置", len(r.Changes)))
	default:
		s = l.Pick(fmt.Sprintf("Would change %s of %s", count(len(r.Changes), "field", "fields"), what),
			fmt.Sprintf("将修改「%s」的 %d 处", what, len(r.Changes)))
	}
	opened, resolved := 0, 0
	for _, e := range r.Events {
		switch e.Type {
		case core.EventIncidentOpened:
			opened++
		case core.EventIncidentResolved:
			resolved++
		}
	}
	if opened > 0 {
		s += l.Pick(", and open "+count(opened, "incident", "incidents"), fmt.Sprintf("，并新开 %d 个事件", opened))
	}
	if resolved > 0 {
		s += l.Pick(", and resolve "+count(resolved, "incident", "incidents"), fmt.Sprintf("，并解决 %d 个事件", resolved))
	}
	return s + l.Pick(".", "。")
}

// viewable are the subjects a change can be compared on, before and after.
var viewable = map[string]bool{
	core.SubjectMeter: true, core.SubjectReminder: true, core.SubjectAccount: true, core.SubjectChannel: true,
	core.SubjectAgent: true, core.SubjectSettings: true, core.SubjectProvider: true, core.SubjectIncident: true,
	core.SubjectProposal: true,
}

func lowerFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToLower(s[:1]) + s[1:]
}

// count says a number of things in English: "1 field", "2 fields".
func count(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

// ---------- refusals ----------

func forbidden(p Principal, op *Op) *Error {
	switch {
	case op.Keys && p.Agent != nil && p.Agent.MayPropose(op.Scope):
		return notProposable(op)
	case op.Audience == PeopleOnly:
		return &Error{Code: CodeForbidden, Status: 403, Message: op.Name + " is for the person to do, not an agent",
			Hint: "tell the person what you need decided; it waits for them in the dashboard"}
	case op.Audience == AgentsOnly:
		return &Error{Code: CodeForbidden, Status: 403, Message: op.Name + " is for an agent, not the person"}
	}
	return &Error{Code: CodeForbidden, Status: 403, Scope: op.Scope,
		Message: fmt.Sprintf("%s needs the %s scope, which %s does not have", op.Name, op.Scope, p.Actor.Name),
		Hint:    "ask the person to grant it under Settings → Agents, directly or by proposal; do not try another way around it"}
}

// notProposable refuses to put an operation that hands out or brings in
// agents' keys to the person as a proposal.
func notProposable(op *Op) *Error {
	return &Error{Code: CodeForbidden, Status: 403, Scope: op.Scope,
		Message: fmt.Sprintf("%s needs the %s scope held directly: it hands out or brings in agents' keys, and a key never passes through a proposal, which every agent can read", op.Name, op.Scope),
		Hint:    "ask the person to do it themselves, in the dashboard's settings"}
}

func (o *Ops) unknown(name string) *Error {
	e := &Error{Code: CodeUnknown, Status: 404, Message: fmt.Sprintf("there is no operation called %q", name)}
	var close []string
	for _, op := range o.list {
		if strings.Contains(op.Name, name) || strings.Contains(name, op.Name) || sharesWord(op.Name, name) ||
			distance(op.Name, name) <= 2 {
			close = append(close, op.Name)
		}
	}
	if len(close) > 0 {
		e.Hint = "did you mean " + strings.Join(close[:min(len(close), 5)], ", ") + "?"
	} else {
		e.Hint = "GET /api/v1/ops lists them all"
	}
	return e
}

// distance is the edit distance between two names: a typo is the commonest
// way to miss one.
func distance(a, b string) int {
	prev := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur := make([]int, len(b)+1)
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev = cur
	}
	return prev[len(b)]
}

func sharesWord(a, b string) bool {
	for _, w := range strings.Split(b, "_") {
		if len(w) > 3 && strings.Contains(a, w) {
			return true
		}
	}
	return false
}

// actorName is how an entry names whoever did it, to the one reading.
func actorName(a core.Actor, reader Principal, l i18n.Lang) string {
	switch {
	case a.IsPerson() && reader.IsPerson():
		return l.Pick("You", "你")
	case a.IsPerson():
		return l.Pick("the owner", "用户")
	case a.Kind == core.ActorSystem:
		return "QuotaPulse"
	}
	return a.Name
}
