package ops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/itswl/quotapulse/internal/core"
	"github.com/itswl/quotapulse/internal/engine"
	"github.com/itswl/quotapulse/internal/store"
)

// Proposals: a change an agent may ask for but not make. The call is checked
// and rehearsed when it is made, so the person sees exactly what it would
// do; it waits as an approval incident, announced like any other; and when
// the person approves it, it is carried out as the agent's own change,
// approved by them.

// ProposalView is a proposal as anyone may read it: its input with secrets
// masked, and what it would do in the reader's language.
type ProposalView struct {
	ID      string        `json:"id"`
	Op      string        `json:"op" jsonschema:"the operation asked for"`
	Title   string        `json:"title" jsonschema:"the operation in words"`
	Agent   core.Actor    `json:"agent" jsonschema:"the agent that asked"`
	Reason  string        `json:"reason,omitempty" jsonschema:"why it asked"`
	Subject *EntrySubject `json:"subject,omitempty"`
	State   string        `json:"state" jsonschema:"pending, approved, failed (approved, but the change could not be made), rejected, withdrawn or expired"`
	// Input is what the operation is called with, secrets masked.
	Input map[string]any `json:"input" jsonschema:"what the operation is to be called with; secrets masked"`
	// Would, Changes and Events are the rehearsal made when it was asked.
	Would        string      `json:"would,omitempty" jsonschema:"what it would do, in a sentence, as rehearsed when it was asked for"`
	Changes      []Change    `json:"changes,omitempty"`
	Events       []Entry     `json:"events,omitempty" jsonschema:"what it would write to the log and set off"`
	DecidedBy    *core.Actor `json:"decided_by,omitempty"`
	DecidedAt    *time.Time  `json:"decided_at,omitempty"`
	DecisionNote string      `json:"decision_note,omitempty"`
	Result       any         `json:"result,omitempty" jsonschema:"what the operation answered when it was carried out"`
	Error        string      `json:"error,omitempty" jsonschema:"why it could not be carried out"`
	IncidentID   string      `json:"incident_id,omitempty" jsonschema:"the approval incident that asks the person"`
	CreatedAt    time.Time   `json:"created_at"`
	ExpiresAt    time.Time   `json:"expires_at"`
}

// preview is what is kept of a rehearsal with a proposal: the facts, so it
// can be told again in any language.
type preview struct {
	Rehearsed bool         `json:"rehearsed"`
	Created   bool         `json:"created,omitempty"`
	Removed   bool         `json:"removed,omitempty"`
	Changes   []Change     `json:"changes,omitempty"`
	Events    []core.Event `json:"events,omitempty"`
}

func (o *Ops) proposalView(ctx context.Context, c *Call, p core.Proposal) ProposalView {
	l := c.l()
	v := ProposalView{
		ID: p.ID, Op: p.Op, Title: p.Op, Agent: p.Agent, Reason: p.Reason, State: p.State,
		Input: masked(p.Input), DecidedBy: p.DecidedBy, DecidedAt: p.DecidedAt, DecisionNote: p.DecisionNote,
		Error: p.Error, CreatedAt: p.CreatedAt, ExpiresAt: p.ExpiresAt,
	}
	op, known := o.byName[p.Op]
	if known {
		v.Title = l.Pick(op.Title, op.TitleZH)
	}
	if p.SubjectType != "" {
		v.Subject = &EntrySubject{Type: p.SubjectType, ID: p.SubjectID, Name: p.SubjectName}
	}
	if p.Result != nil {
		var result any
		if json.Unmarshal(p.Result, &result) == nil {
			v.Result = maskValue("", result)
		}
	}
	var pre preview
	if raw, err := json.Marshal(p.Preview); err == nil {
		_ = json.Unmarshal(raw, &pre)
	}
	if pre.Rehearsed && known {
		v.Changes = pre.Changes
		v.Events, _ = o.entries(ctx, c, pre.Events)
		r := Rehearsal{Created: pre.Created, Removed: pre.Removed, Changes: pre.Changes, Events: v.Events}
		rc := &Call{Principal: c.Principal, Lang: c.Lang, op: op, subject: subjectRef{Type: p.SubjectType, ID: p.SubjectID, Name: p.SubjectName}}
		v.Would = would(rc, r)
	}
	if incidents, err := o.e.Store().Incidents(ctx, store.IncidentFilter{SubjectType: core.SubjectProposal, SubjectID: p.ID, Limit: 1}); err == nil && len(incidents) > 0 {
		v.IncidentID = incidents[0].ID
	}
	return v
}

// secretWords mark an input field whose value is a secret.
var secretWords = []string{"credential", "config", "key", "secret", "token", "password", "subscription", "authorization"}

// masked is an input with its secrets hidden.
func masked(raw json.RawMessage) map[string]any {
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil || m == nil {
		return map[string]any{}
	}
	out, _ := maskValue("", m).(map[string]any)
	return out
}

func maskValue(key string, v any) any {
	secret := false
	for _, w := range secretWords {
		if strings.Contains(strings.ToLower(key), w) {
			secret = true
		}
	}
	switch x := v.(type) {
	case map[string]any:
		out := map[string]any{}
		for k, inner := range x {
			if secret {
				out[k] = mask(inner)
			} else {
				out[k] = maskValue(k, inner)
			}
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, inner := range x {
			out[i] = maskValue(key, inner)
		}
		return out
	}
	if secret {
		return mask(v)
	}
	return v
}

func mask(v any) any {
	if s, ok := v.(string); ok && s == "" {
		return ""
	}
	return "••••"
}

// ProposedOut is what an agent is told when its call became a proposal.
type ProposedOut struct {
	Proposed bool         `json:"proposed" jsonschema:"always true: nothing has changed yet"`
	Proposal ProposalView `json:"proposal"`
	Next     string       `json:"next" jsonschema:"what happens now"`
}

// propose turns a call into a proposal: checked, rehearsed, stored, and put
// to the person. Given an idempotency key, a retry is answered with the
// proposal the first call made, as it stands now, instead of asking twice.
func (o *Ops) propose(ctx context.Context, c *Call, op *Op, input json.RawMessage, key string) (ProposedOut, error) {
	if c.Principal.Agent == nil {
		return ProposedOut{}, invalidf("only an agent proposes; the person just does it")
	}
	if c.Principal.Agent.Kind != core.AgentKindAgent {
		return ProposedOut{}, invalidf("%s is an integration; only an agent can propose", c.Actor.Name)
	}
	if op.Keys {
		return ProposedOut{}, notProposable(op)
	}
	// A retry is answered before anything is rehearsed again: what the
	// proposal would do may have changed since, and it was asked once.
	if out, ok, err := o.replayProposal(ctx, c, op, key); err != nil || ok {
		return out, err
	}
	// A change that cannot be made is refused now, not after the person
	// has approved it.
	rc := &Call{Principal: c.Principal, Actor: c.Actor, Lang: c.Lang, Reason: c.Reason, op: op}
	pre := preview{}
	if op.Rehearsable() {
		var events []core.Event
		err := o.e.Rehearse(ctx, func(ctx context.Context) error {
			start, err := o.e.LastEventID(ctx)
			if err != nil {
				return err
			}
			if _, err := op.handle(ctx, rc, input); err != nil {
				return err
			}
			changes, err := o.write(ctx, rc)
			if err != nil {
				return err
			}
			pre.Changes = trimChanges(changes)
			pre.Created, pre.Removed = o.createdOrRemoved(ctx, rc)
			events, err = o.e.Events(ctx, store.EventFilter{Forward: true, After: start, Limit: 50})
			return err
		})
		if err != nil {
			return ProposedOut{}, err
		}
		pre.Rehearsed, pre.Events = true, events
	} else if err := decodeStrict(input, newOf(op)); err != nil {
		return ProposedOut{}, err
	}

	p := core.Proposal{
		Op: op.Name, Input: input, Reason: c.Reason, Agent: c.Actor.Ref(),
		SubjectType: rc.subject.Type, SubjectID: rc.subject.ID, SubjectName: rc.subject.Name, Preview: asMap(pre),
	}
	ask := engine.ApprovalData{Op: op.Name, Title: op.Title, TitleZH: op.TitleZH, Reason: c.Reason, Subject: rc.subject.Name}
	for _, ch := range pre.Changes {
		ask.Changes = append(ask.Changes, fmt.Sprintf("%s: %s → %s", ch.Field, brief(ch.Before), brief(ch.After)))
	}
	l := c.l()
	var out ProposedOut
	err := o.e.Atomic(ctx, func(ctx context.Context) error {
		// Again under the lock: two retries at once ask once.
		if first, ok, err := o.replayProposal(ctx, c, op, key); err != nil || ok {
			out = first
			return err
		}
		if err := o.e.Propose(ctx, &p, ask); err != nil {
			return err
		}
		_, err := o.e.Record(ctx, core.Event{
			Type: core.EventProposalCreated, Actor: c.Actor, SubjectType: core.SubjectProposal, SubjectID: p.ID,
			SubjectName: rc.subject.Name, Note: c.Reason,
			Data: map[string]any{"op": op.Name, "title": op.Title, "title_zh": op.TitleZH, "subject": rc.subject.Name, "agent": c.Actor.Name},
		})
		if err != nil {
			return err
		}
		out = ProposedOut{
			Proposed: true, Proposal: o.proposalView(ctx, c, p),
			Next: l.Pick("Nothing has changed yet: the person has been asked. Their decision shows in your inbox and in changes as proposal.approved, proposal.rejected or proposal.failed.",
				"还没有任何改动：已经请用户决定。结果会出现在你的 inbox 和 changes 里：proposal.approved、proposal.rejected 或 proposal.failed。"),
		}
		if key == "" {
			return nil
		}
		raw, err := json.Marshal(out)
		if err != nil {
			return err
		}
		return o.e.Store().RememberIdempotent(ctx, c.Actor.ID, key, store.Replay{Op: op.Name, Status: 202, Response: raw}, o.e.Now())
	})
	if err != nil {
		return ProposedOut{}, err
	}
	return out, nil
}

// replayProposal answers a call with an idempotency key that already made a
// proposal: with that proposal, as it stands now.
func (o *Ops) replayProposal(ctx context.Context, c *Call, op *Op, key string) (ProposedOut, bool, error) {
	if key == "" {
		return ProposedOut{}, false, nil
	}
	replay, ok, err := o.e.Store().Idempotent(ctx, c.Actor.ID, key, o.e.Now())
	if err != nil || !ok {
		return ProposedOut{}, false, err
	}
	if replay.Op != op.Name {
		return ProposedOut{}, false, &Error{Code: CodeConflict, Status: 409,
			Message: fmt.Sprintf("this idempotency key was used for %s, not %s", replay.Op, op.Name)}
	}
	var out ProposedOut
	if json.Unmarshal(replay.Response, &out) != nil || out.Proposal.ID == "" {
		// Not a proposal's answer: the key was used for the change itself.
		return ProposedOut{}, false, &Error{Code: CodeConflict, Status: 409,
			Message: "this idempotency key was used for a change that was made, not proposed"}
	}
	if first, err := o.e.Proposal(ctx, out.Proposal.ID); err == nil {
		out.Proposal = o.proposalView(ctx, c, first)
	}
	return out, true, nil
}

// newOf is a pointer to a new value of an operation's input type, to check
// an input against.
func newOf(op *Op) any { return newValue(op.in) }

// brief is a value in a few characters, for a line in a message.
func brief(v any) string {
	if v == nil {
		return "—"
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	s := string(raw)
	if len([]rune(s)) > 60 {
		s = string([]rune(s)[:57]) + "…"
	}
	return strings.Trim(s, `"`)
}

// ---------- the operations ----------

type proposeIn struct {
	Operation string         `json:"operation" jsonschema:"the operation to propose, by name"`
	Input     map[string]any `json:"input,omitempty" jsonschema:"what to call it with: its own input, as you would call it"`
}

func (o *Ops) proposeOp(ctx context.Context, c *Call, in proposeIn) (ProposedOut, error) {
	op, ok := o.byName[strings.TrimSpace(in.Operation)]
	if !ok {
		return ProposedOut{}, o.unknown(in.Operation)
	}
	if !op.Writes() {
		return ProposedOut{}, invalidf("%s changes nothing: just call it", op.Name)
	}
	if op.Name == "propose" {
		return ProposedOut{}, invalidf("propose the operation itself, not propose")
	}
	if op.Keys {
		return ProposedOut{}, notProposable(op)
	}
	if c.Principal.GrantFor(op) == Denied {
		return ProposedOut{}, forbidden(c.Principal, op)
	}
	input := in.Input
	if input == nil {
		input = map[string]any{}
	}
	if err := op.inResolved.Validate(input); err != nil {
		return ProposedOut{}, invalidf("the input does not fit %s: %s", op.Name, strings.TrimPrefix(err.Error(), "validating root: "))
	}
	delete(input, fieldReason)
	delete(input, fieldDryRun)
	raw, _ := json.Marshal(input)
	return o.propose(ctx, c, op, raw, "")
}

type listProposalsIn struct {
	State string `json:"state,omitempty" jsonschema:"pending (the default), decided, or all"`
	Agent string `json:"agent,omitempty" jsonschema:"only one agent's, by name or id"`
	Limit int    `json:"limit,omitempty" jsonschema:"1-200, default 50"`
}

type listProposalsOut struct {
	Context
	Proposals []ProposalView `json:"proposals" jsonschema:"newest first"`
}

func (o *Ops) listProposals(ctx context.Context, c *Call, in listProposalsIn) (listProposalsOut, error) {
	limit := in.Limit
	if limit == 0 {
		limit = 50
	}
	if limit < 1 || limit > 200 {
		return listProposalsOut{}, invalidf("limit must be between 1 and 200")
	}
	filter := store.ProposalFilter{Limit: limit}
	decided := false
	switch in.State {
	case "", core.ProposalPending:
		filter.State = core.ProposalPending
	case "decided":
		decided = true
		filter.Limit = 500
	case "all":
	default:
		return listProposalsOut{}, invalidf("state must be pending, decided or all")
	}
	if in.Agent != "" {
		a, err := o.findAgent(ctx, c, in.Agent)
		if err != nil {
			return listProposalsOut{}, err
		}
		filter.AgentID = a.ID
	}
	settings, err := o.e.Settings(ctx)
	if err != nil {
		return listProposalsOut{}, err
	}
	all, err := o.e.Proposals(ctx, filter)
	if err != nil {
		return listProposalsOut{}, err
	}
	out := listProposalsOut{Context: o.contextOf(c, settings), Proposals: []ProposalView{}}
	for _, p := range all {
		if decided && p.Open() {
			continue
		}
		if len(out.Proposals) == limit {
			break
		}
		out.Proposals = append(out.Proposals, o.proposalView(ctx, c, p))
	}
	return out, nil
}

type proposalRefIn struct {
	Proposal string `json:"proposal" jsonschema:"the proposal's id"`
}

type proposalOut struct {
	Context
	Proposal ProposalView `json:"proposal"`
}

func (o *Ops) proposalResult(ctx context.Context, c *Call, id string) (proposalOut, error) {
	settings, err := o.e.Settings(ctx)
	if err != nil {
		return proposalOut{}, err
	}
	p, err := o.e.Proposal(ctx, id)
	if err != nil {
		return proposalOut{}, err
	}
	return proposalOut{Context: o.contextOf(c, settings), Proposal: o.proposalView(ctx, c, p)}, nil
}

func (o *Ops) loadProposal(ctx context.Context, ref string) (core.Proposal, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return core.Proposal{}, invalidf("proposal is required: an id from inbox or list_proposals")
	}
	p, err := o.e.Proposal(ctx, ref)
	if errors.Is(err, store.ErrNotFound) {
		return p, notFound("proposal", ref, "proposal ids come from inbox and list_proposals")
	}
	return p, err
}

func (o *Ops) getProposal(ctx context.Context, c *Call, in proposalRefIn) (proposalOut, error) {
	p, err := o.loadProposal(ctx, in.Proposal)
	if err != nil {
		return proposalOut{}, err
	}
	return o.proposalResult(ctx, c, p.ID)
}

type decideIn struct {
	Proposal string `json:"proposal" jsonschema:"the proposal's id"`
	Note     string `json:"note,omitempty" jsonschema:"a word for the agent: why, or what to do instead"`
}

func decided(p core.Proposal) *Error {
	return &Error{Code: CodeAlreadyDecided, Status: 409, Message: fmt.Sprintf("this proposal was already %s", p.State)}
}

// approve carries an agent's proposal out, as the agent's own change, and
// closes it: approved when the change was made, failed when it could not be.
func (o *Ops) approveProposal(ctx context.Context, c *Call, in decideIn) (proposalOut, error) {
	p, err := o.loadProposal(ctx, in.Proposal)
	if err != nil {
		return proposalOut{}, err
	}
	if !p.Open() {
		return proposalOut{}, decided(p)
	}
	op, ok := o.byName[p.Op]
	switch {
	case !ok || p.Input == nil:
		p.Error = "this build cannot carry it out: the operation is gone, or the input cannot be read"
	case op.Keys:
		// Asked for before such changes stopped being proposed: still not
		// carried out, for the same reason.
		p.Error = op.Name + " is never carried out from a proposal: it hands out or brings in agents' keys. Do it yourself in the dashboard"
	}
	if p.Error != "" {
		if err := o.closeProposal(ctx, c, &p, core.ProposalFailed, core.EventProposalFailed, in.Note); err != nil {
			return proposalOut{}, err
		}
		return o.proposalResult(ctx, c, p.ID)
	}
	// The change is the agent's: it asked for it. The person approved it.
	a, err := o.e.Agent(ctx, p.Agent.ID)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			return proposalOut{}, err
		}
		p.Error = "the agent that asked for it was removed"
		if err := o.closeProposal(ctx, c, &p, core.ProposalFailed, core.EventProposalFailed, in.Note); err != nil {
			return proposalOut{}, err
		}
		return o.proposalResult(ctx, c, p.ID)
	}
	agent := AgentPrincipal(a, c.Actor.Via)
	ac := &Call{Principal: agent, Actor: agent.Actor, Lang: c.Lang, Reason: p.Reason, Approved: &p, op: op}

	var runErr error
	if op.Atomic {
		// The change and the decision commit together. The proposal is read
		// again under the lock: it may have been decided since.
		err = o.e.Atomic(ctx, func(ctx context.Context) error {
			if err := o.reload(ctx, &p); err != nil {
				return err
			}
			out, err := op.handle(ctx, ac, p.Input)
			if err != nil {
				runErr = err
				return err
			}
			if _, err := o.write(ctx, ac); err != nil {
				return err
			}
			p.Result = raw(out)
			return o.decide(ctx, c, &p, core.ProposalApproved, core.EventProposalApproved, in.Note)
		})
		if runErr != nil {
			p.Error = AsError(runErr, o.log).Message
			err = o.closeProposal(ctx, c, &p, core.ProposalFailed, core.EventProposalFailed, in.Note)
		}
		if err != nil {
			return proposalOut{}, err
		}
		return o.proposalResult(ctx, c, p.ID)
	}

	// A change that reaches outside — a message, a backup — cannot be undone
	// if the decision then fails to save. So the proposal is approved first,
	// which nobody can then undo either, and failed after if the change does
	// not work out.
	err = o.e.Atomic(ctx, func(ctx context.Context) error {
		if err := o.reload(ctx, &p); err != nil {
			return err
		}
		return o.decide(ctx, c, &p, core.ProposalApproved, core.EventProposalApproved, in.Note)
	})
	if err != nil {
		return proposalOut{}, err
	}
	out, runErr := op.handle(ctx, ac, p.Input)
	// From here on the outcome is written down whatever happens to the
	// request: the person closing the tab must not leave it approved with
	// nothing to show for it.
	after := context.WithoutCancel(ctx)
	if runErr != nil {
		why := AsError(runErr, o.log).Message
		err = o.e.Atomic(after, func(ctx context.Context) error {
			if err := o.e.FailApproved(ctx, &p, why); err != nil {
				return err
			}
			return o.recordDecision(ctx, c, &p, core.EventProposalFailed, "")
		})
	} else {
		// The change was made: a log entry that cannot be written does not
		// unmake it.
		if _, err := o.write(after, ac); err != nil {
			o.log.Error("could not write an approved change to the log", "op", op.Name, "error", err)
		}
		err = o.e.Atomic(after, func(ctx context.Context) error {
			return o.e.SetProposalResult(ctx, &p, raw(out))
		})
	}
	if err != nil {
		return proposalOut{}, err
	}
	return o.proposalResult(ctx, c, p.ID)
}

// reload reads a proposal again, inside the transaction that decides it, and
// refuses if it is no longer pending.
func (o *Ops) reload(ctx context.Context, p *core.Proposal) error {
	fresh, err := o.e.Proposal(ctx, p.ID)
	if err != nil {
		return err
	}
	*p = fresh
	if !p.Open() {
		return decided(*p)
	}
	return nil
}

// closeProposal decides a proposal in a transaction of its own.
func (o *Ops) closeProposal(ctx context.Context, c *Call, p *core.Proposal, state, event, note string) error {
	why := p.Error
	return o.e.Atomic(ctx, func(ctx context.Context) error {
		if err := o.reload(ctx, p); err != nil {
			return err
		}
		p.Error = why
		return o.decide(ctx, c, p, state, event, note)
	})
}

// decide closes a proposal and writes it down. Whoever decides second is
// told how it was decided.
func (o *Ops) decide(ctx context.Context, c *Call, p *core.Proposal, state, event, note string) error {
	if err := o.e.Decide(ctx, p, state, c.Actor, note); err != nil {
		if errors.Is(err, engine.ErrDecided) {
			return decided(*p)
		}
		return err
	}
	return o.recordDecision(ctx, c, p, event, note)
}

func (o *Ops) recordDecision(ctx context.Context, c *Call, p *core.Proposal, event, note string) error {
	op := o.byName[p.Op]
	data := map[string]any{"op": p.Op, "subject": p.SubjectName, "agent": p.Agent.Name, "state": p.State}
	if op != nil {
		data["title"], data["title_zh"] = op.Title, op.TitleZH
	}
	if p.Error != "" {
		data["error"] = p.Error
	}
	actor := c.Actor
	if event == core.EventProposalFailed {
		actor = core.System
	}
	_, err := o.e.Record(ctx, core.Event{
		Type: event, Actor: actor, SubjectType: core.SubjectProposal, SubjectID: p.ID, SubjectName: p.SubjectName,
		Note: strings.TrimSpace(note), Data: data,
	})
	return err
}

func (o *Ops) rejectProposal(ctx context.Context, c *Call, in decideIn) (proposalOut, error) {
	p, err := o.loadProposal(ctx, in.Proposal)
	if err != nil {
		return proposalOut{}, err
	}
	if !p.Open() {
		return proposalOut{}, decided(p)
	}
	c.Unchanged() // written down by decide, with the note
	if err := o.decide(ctx, c, &p, core.ProposalRejected, core.EventProposalRejected, in.Note); err != nil {
		return proposalOut{}, err
	}
	return o.proposalResult(ctx, c, p.ID)
}

func (o *Ops) withdrawProposal(ctx context.Context, c *Call, in decideIn) (proposalOut, error) {
	p, err := o.loadProposal(ctx, in.Proposal)
	if err != nil {
		return proposalOut{}, err
	}
	if p.Agent.ID != c.Actor.ID {
		return proposalOut{}, &Error{Code: CodeProposalNotYours, Status: 403, Message: "only the agent that made a proposal can withdraw it"}
	}
	if !p.Open() {
		return proposalOut{}, decided(p)
	}
	c.Unchanged()
	if err := o.decide(ctx, c, &p, core.ProposalWithdrawn, core.EventProposalWithdrawn, in.Note); err != nil {
		return proposalOut{}, err
	}
	return o.proposalResult(ctx, c, p.ID)
}
