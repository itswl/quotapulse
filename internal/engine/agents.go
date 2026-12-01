package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/itswl/quotapulse/internal/core"
	"github.com/itswl/quotapulse/internal/store"
)

// Agents work QuotaPulse next to the person. This file is what the engine
// knows about them: who they are and what they may do, the log every change
// is written to, who owns an incident and how it is handed from one to the
// other, and the proposals an agent makes for the person to decide.

// ---------- agents ----------

// AgentInput creates or changes an agent. A nil field is left as it is.
type AgentInput struct {
	Name        *string    `json:"name"`
	Kind        *string    `json:"kind"`
	Description *string    `json:"description"`
	Scopes      *[]string  `json:"scopes"`
	Propose     *[]string  `json:"propose"`
	Enabled     *bool      `json:"enabled"`
	ExpiresAt   *time.Time `json:"expires_at"`
	// NoExpiry clears an expiry.
	NoExpiry bool `json:"-"`
}

// NewAgent is an agent together with its key, which exists only in the one
// answer that hands it out.
type NewAgent struct {
	core.Agent
	Key string `json:"key"`
}

// scopesOf keeps the known scopes, in canonical order, without duplicates.
func scopesOf(field string, in []string) ([]string, error) {
	for _, scope := range in {
		if !slices.Contains(core.Scopes, scope) {
			return nil, invalid("%s must be among %s", field, strings.Join(core.Scopes, ", "))
		}
	}
	out := []string{}
	for _, scope := range core.Scopes {
		if slices.Contains(in, scope) {
			out = append(out, scope)
		}
	}
	return out, nil
}

func (e *Engine) applyAgent(a *core.Agent, in AgentInput) error {
	var err error
	if in.Name != nil {
		if a.Name, err = cleanName("name", *in.Name); err != nil {
			return err
		}
	}
	if in.Kind != nil {
		if !slices.Contains(core.AgentKinds, *in.Kind) {
			return invalid("kind must be agent or integration")
		}
		a.Kind = *in.Kind
	}
	if in.Description != nil {
		a.Description = strings.TrimSpace(*in.Description)
		if len([]rune(a.Description)) > 500 {
			return invalid("description is longer than 500 characters")
		}
	}
	if in.Scopes != nil {
		if a.Scopes, err = scopesOf("scopes", *in.Scopes); err != nil {
			return err
		}
	}
	if in.Propose != nil {
		if a.Propose, err = scopesOf("propose", *in.Propose); err != nil {
			return err
		}
	}
	// A scope held directly needs no proposal; admin held directly covers
	// every proposal there could be.
	a.Propose = slices.DeleteFunc(slices.Clone(a.Propose), func(scope string) bool { return a.Allows(scope) })
	if a.Kind == core.AgentKindIntegration && len(a.Propose) > 0 {
		return invalid("an integration cannot propose changes; make it an agent, or grant the scope directly")
	}
	if len(a.Scopes)+len(a.Propose) == 0 {
		return invalid("an agent needs at least one scope, directly or by proposal")
	}
	if in.Enabled != nil {
		a.Enabled = *in.Enabled
	}
	if in.NoExpiry {
		a.ExpiresAt = nil
	} else if in.ExpiresAt != nil {
		if !in.ExpiresAt.After(e.now()) {
			return invalid("expires_at must be in the future")
		}
		at := in.ExpiresAt.UTC().Truncate(time.Second)
		a.ExpiresAt = &at
	}
	return nil
}

// Agents lists the agents by name.
func (e *Engine) Agents(ctx context.Context) ([]core.Agent, error) { return e.store.Agents(ctx) }

// Agent loads one agent.
func (e *Engine) Agent(ctx context.Context, id string) (core.Agent, error) {
	return e.store.Agent(ctx, id)
}

// CreateAgent makes an agent and its first key.
func (e *Engine) CreateAgent(ctx context.Context, in AgentInput) (NewAgent, error) {
	if in.Name == nil {
		return NewAgent{}, invalid("name is required")
	}
	a := core.Agent{Kind: core.AgentKindAgent, Enabled: true, Scopes: []string{}, Propose: []string{}}
	if err := e.applyAgent(&a, in); err != nil {
		return NewAgent{}, err
	}
	key, err := e.store.CreateAgent(ctx, &a, e.now())
	if errors.Is(err, store.ErrConflict) {
		return NewAgent{}, invalid("an agent named %q already exists", a.Name)
	} else if err != nil {
		return NewAgent{}, err
	}
	e.changed(ctx, ChangedSettings)
	return NewAgent{Agent: a, Key: key}, nil
}

// UpdateAgent changes an agent. An agent that can no longer own incidents —
// made an integration, or switched off — stops being the first responder.
func (e *Engine) UpdateAgent(ctx context.Context, id string, in AgentInput) (core.Agent, error) {
	a, err := e.store.Agent(ctx, id)
	if err != nil {
		return a, err
	}
	if err := e.applyAgent(&a, in); err != nil {
		return a, err
	}
	if err := e.store.UpdateAgent(ctx, a, e.now()); err != nil {
		if errors.Is(err, store.ErrConflict) {
			return a, invalid("an agent named %q already exists", a.Name)
		}
		return a, err
	}
	if !a.Enabled || a.Kind != core.AgentKindAgent {
		if err := e.dropResponder(ctx, a.ID); err != nil {
			return a, err
		}
	}
	e.changed(ctx, ChangedSettings)
	return e.store.Agent(ctx, id)
}

// RotateKey gives an agent a new key; the old one stops working at once.
func (e *Engine) RotateKey(ctx context.Context, id string) (NewAgent, error) {
	key, _, err := e.store.RotateKey(ctx, id, e.now())
	if err != nil {
		return NewAgent{}, err
	}
	a, err := e.store.Agent(ctx, id)
	if err != nil {
		return NewAgent{}, err
	}
	e.changed(ctx, ChangedSettings)
	return NewAgent{Agent: a, Key: key}, nil
}

// DeleteAgent removes an agent and its key. Its open work goes back to
// nobody, it stops being the first responder, and the channels that woke it
// are switched off, kept for whoever wants to reuse them. What it did stays
// in the log under its name.
func (e *Engine) DeleteAgent(ctx context.Context, id string) error {
	a, err := e.store.Agent(ctx, id)
	if err != nil {
		return err
	}
	ctx, release := e.Hold(ctx)
	defer release()
	work, err := e.store.OpenIncidentsAssignedTo(ctx, a.Actor(""))
	if err != nil {
		return err
	}
	now := e.stamp()
	for _, inc := range work {
		inc.Assignee, inc.AssignedAt, inc.UpdatedAt = nil, nil, now
		if err := e.store.SaveIncident(ctx, inc); err != nil {
			return err
		}
	}
	channels, err := e.store.Channels(ctx)
	if err != nil {
		return err
	}
	for _, c := range channels {
		if c.AgentID == id {
			c.AgentID, c.Enabled = "", false
			if err := e.store.UpdateChannel(ctx, c, now); err != nil {
				return err
			}
		}
	}
	if err := e.dropResponder(ctx, id); err != nil {
		return err
	}
	if err := e.withdrawFor(ctx, a); err != nil {
		return err
	}
	if err := e.store.DeleteAgent(ctx, id); err != nil {
		return err
	}
	e.changed(ctx, ChangedSettings)
	e.changed(ctx, ChangedIncidents)
	return nil
}

// dropResponder stops an agent from being the first responder.
func (e *Engine) dropResponder(ctx context.Context, id string) error {
	s, err := e.store.Settings(ctx)
	if err != nil || s.Responder.Agent != id {
		return err
	}
	s.Responder.Agent = ""
	return e.store.SaveSettings(ctx, s)
}

// Authenticate resolves an agent's key.
func (e *Engine) Authenticate(ctx context.Context, key string) (core.Agent, bool) {
	now := e.now()
	a, ok := e.store.Resolve(ctx, key, now)
	if !ok {
		return a, false
	}
	// When it was last seen is worth a write but not a wait: behind an
	// operation in progress — a long import — it is left for a later call.
	if e.mu.TryLock() {
		if err := e.store.Seen(ctx, a, now); err != nil {
			e.log.Warn("could not note when an agent was seen", "error", err)
		}
		e.mu.Unlock()
	}
	return a, true
}

// SetCursor moves an agent's feed on. It waits its turn behind an operation
// in progress rather than racing it for the database.
func (e *Engine) SetCursor(ctx context.Context, id string, cursor int64) error {
	defer e.lock(ctx)()
	return e.store.SetCursor(ctx, id, cursor)
}

// responder is the agent that answers first, when there is one that can.
func (e *Engine) responder(ctx context.Context, s core.Settings) (core.Agent, bool) {
	if s.Responder.Agent == "" {
		return core.Agent{}, false
	}
	a, err := e.store.Agent(ctx, s.Responder.Agent)
	if err != nil || !a.Enabled || a.Kind != core.AgentKindAgent || a.Expired(e.now()) {
		return core.Agent{}, false
	}
	return a, true
}

// ---------- the log ----------

// signal wakes everyone waiting for the next entry in the log.
type signal struct {
	mu sync.Mutex
	ch chan struct{}
}

func (s *signal) wait() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ch == nil {
		s.ch = make(chan struct{})
	}
	return s.ch
}

func (s *signal) fire() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ch != nil {
		close(s.ch)
		s.ch = nil
	}
}

// Logged is closed once a new entry is in the log. Take it before reading
// the log, then wait on it: an entry written in between still wakes you.
func (e *Engine) Logged() <-chan struct{} { return e.logged.wait() }

// Record writes an entry to the log. Within an operation it is part of the
// operation's transaction, and listeners hear of it after the commit.
func (e *Engine) Record(ctx context.Context, ev core.Event) (core.Event, error) {
	if ev.Actor.IsZero() {
		ev.Actor = core.System
	}
	if err := e.store.AddEvent(ctx, &ev, e.now()); err != nil {
		return ev, err
	}
	e.store.AfterCommit(ctx, e.logged.fire)
	e.changed(ctx, ChangedActivity)
	return ev, nil
}

// record writes an entry QuotaPulse makes itself. A log that cannot be
// written is not worth failing the evaluation that noticed something.
func (e *Engine) record(ctx context.Context, ev core.Event) {
	if _, err := e.Record(ctx, ev); err != nil {
		e.log.Error("could not write to the log", "type", ev.Type, "error", err)
	}
}

// Events reads the log.
func (e *Engine) Events(ctx context.Context, f store.EventFilter) ([]core.Event, error) {
	return e.store.Events(ctx, f)
}

// LastEventID is the present, as a cursor.
func (e *Engine) LastEventID(ctx context.Context) (int64, error) { return e.store.LastEventID(ctx) }

// incidentEvent is a log entry about an incident, with what it was then.
func incidentEvent(typ string, actor core.Actor, inc core.Incident) core.Event {
	return core.Event{
		Type: typ, Actor: actor, SubjectType: inc.SubjectType, SubjectID: inc.SubjectID, SubjectName: inc.Title,
		IncidentID: inc.ID,
		Data: map[string]any{
			"kind": inc.Kind, "reason": inc.Reason, "severity": string(inc.Severity), "facts": inc.Data,
		},
	}
}

// ---------- who owns an incident ----------

// openIncident loads an incident that is still open.
func (e *Engine) openIncident(ctx context.Context, id string) (core.Incident, error) {
	inc, err := e.store.Incident(ctx, id)
	if err != nil {
		return inc, err
	}
	if inc.State != core.StateOpen {
		return inc, invalid("this incident is already resolved")
	}
	return inc, nil
}

// assignee resolves who an incident can be given to: the person, or an
// agent that is enabled and is an agent rather than an integration.
func (e *Engine) assignee(ctx context.Context, to core.Actor) (core.Actor, error) {
	switch to.Kind {
	case core.ActorPerson:
		return core.Owner("").Ref(), nil
	case core.ActorAgent:
		a, err := e.store.Agent(ctx, to.ID)
		if errors.Is(err, store.ErrNotFound) {
			return to, invalid("there is no agent %q", to.ID)
		} else if err != nil {
			return to, err
		}
		if a.Kind != core.AgentKindAgent {
			return to, invalid("%s is an integration; only an agent can own an incident", a.Name)
		}
		if !a.Enabled {
			return to, invalid("%s is switched off", a.Name)
		}
		return a.Actor("").Ref(), nil
	}
	return to, invalid("an incident is given to the person or to an agent")
}

// Ack acknowledges an incident, or takes the acknowledgement back. It stays
// open until its cause is gone; it stops repeating. A message to people
// still held back for the first responder is no longer needed once anyone
// has acknowledged it.
func (e *Engine) Ack(ctx context.Context, id string, acked bool, by core.Actor) (core.Incident, error) {
	defer e.lock(ctx)()
	inc, err := e.openIncident(ctx, id)
	if err != nil {
		return inc, err
	}
	now := e.stamp()
	if acked {
		ref := by.Ref()
		inc.AckedAt, inc.AckedBy = &now, &ref
		if inc.Assignee != nil && inc.Assignee.IsAgent() {
			if _, err := e.store.DropHeldFor(ctx, inc.ID, inc.Assignee.ID, handledPrefix+by.Name+": nobody needed waking"); err != nil {
				return inc, err
			}
		}
	} else {
		was := inc.AckedBy
		inc.AckedAt, inc.AckedBy = nil, nil
		// An agent taking back what an agent acknowledged undoes what that
		// spared the person. The person taking one back is looking at the
		// problem already.
		if was != nil && was.IsAgent() && !by.IsPerson() {
			if err := e.tellIfUntold(ctx, &inc); err != nil {
				return inc, err
			}
		}
	}
	inc.UpdatedAt = now
	if err := e.store.SaveIncident(ctx, inc); err != nil {
		return inc, err
	}
	e.changed(ctx, ChangedIncidents)
	e.changed(ctx, ChangedActivity)
	return inc, nil
}

// Assign gives an incident to the person or an agent, or to nobody when to
// is zero. An agent given an incident by someone else is told on its own
// channels, with the note.
func (e *Engine) Assign(ctx context.Context, id string, to core.Actor, by core.Actor, note string) (core.Incident, error) {
	defer e.lock(ctx)()
	inc, err := e.openIncident(ctx, id)
	if err != nil {
		return inc, err
	}
	now := e.stamp()
	if to.IsZero() {
		inc.Assignee, inc.AssignedAt = nil, nil
	} else {
		owner, err := e.assignee(ctx, to)
		if err != nil {
			return inc, err
		}
		inc.Assignee, inc.AssignedAt = &owner, &now
	}
	inc.UpdatedAt = now
	if err := e.store.SaveIncident(ctx, inc); err != nil {
		return inc, err
	}
	if inc.Assignee != nil && inc.Assignee.IsAgent() && !inc.Assignee.Same(by) {
		s, err := e.store.Settings(ctx)
		if err != nil {
			return inc, err
		}
		e.tellAgent(ctx, inc, inc.Assignee.ID, note, s)
	}
	e.changed(ctx, ChangedIncidents)
	return inc, nil
}

// HandOver gives an incident to the person, with a note saying why, and
// tells them now: what was held back for the agent is dropped, and one
// message goes out instead, carrying the note.
func (e *Engine) HandOver(ctx context.Context, id string, by core.Actor, note string) (core.Incident, error) {
	if strings.TrimSpace(note) == "" {
		return core.Incident{}, invalid("say why in the note: it is what the person reads first")
	}
	defer e.lock(ctx)()
	inc, err := e.openIncident(ctx, id)
	if err != nil {
		return inc, err
	}
	s, err := e.store.Settings(ctx)
	if err != nil {
		return inc, err
	}
	now := e.stamp()
	if inc.Assignee != nil && inc.Assignee.IsAgent() {
		if _, err := e.store.DropHeldFor(ctx, inc.ID, inc.Assignee.ID, "handed over to the person"); err != nil {
			return inc, err
		}
	}
	owner := core.Owner("").Ref()
	inc.Assignee, inc.AssignedAt, inc.UpdatedAt = &owner, &now, now
	// The person is about to hear of it, so a repeat is not due before its time.
	if e.announceAs(ctx, &inc, core.EventHandoff, subjectOf(inc), s, nil, by, note) == 0 {
		e.log.Warn("an incident was handed over, but no channel takes it", "id", inc.ID)
	}
	if err := e.store.SaveIncident(ctx, inc); err != nil {
		return inc, err
	}
	e.changed(ctx, ChangedIncidents)
	return inc, nil
}

// subjectOf rebuilds what an incident is about from the incident itself,
// for a message sent outside an evaluation.
func subjectOf(inc core.Incident) subject {
	sub := subject{Type: inc.SubjectType, ID: inc.SubjectID, Title: inc.Title}
	if inc.SubjectType == core.SubjectChannel {
		sub.SkipChannel = inc.SubjectID
	}
	return sub
}

// tellAgent sends an "assigned to you" message to an agent's own channels.
func (e *Engine) tellAgent(ctx context.Context, inc core.Incident, agentID, note string, s core.Settings) {
	channels, err := e.store.Channels(ctx)
	if err != nil {
		e.log.Error("could not load channels", "error", err)
		return
	}
	only := map[string]bool{}
	for _, c := range channels {
		if c.AgentID == agentID && c.Enabled {
			only[c.ID] = true
		}
	}
	if len(only) > 0 {
		e.announceAs(ctx, &inc, core.EventAssigned, subjectOf(inc), s, only, core.Actor{}, note)
		if err := e.store.SaveIncident(ctx, inc); err != nil {
			e.log.Error("could not save an incident", "error", err)
		}
	}
}

// stamp is now, as stored: UTC, to the second.
func (e *Engine) stamp() time.Time { return e.now().UTC().Truncate(time.Second) }

// MyWork lists what is open and owned by an actor.
func (e *Engine) MyWork(ctx context.Context, actor core.Actor) ([]core.Incident, error) {
	return e.store.OpenIncidentsAssignedTo(ctx, actor)
}

// ---------- proposals ----------

// ApprovalData is what an approval incident says: who asks for what.
type ApprovalData struct {
	Proposal string `json:"proposal"`
	Agent    string `json:"agent"`
	Op       string `json:"op"`
	// Title is the operation in words, in English and in Chinese.
	Title   string   `json:"title"`
	TitleZH string   `json:"title_zh"`
	Reason  string   `json:"reason,omitempty"`
	Subject string   `json:"subject,omitempty"`
	Changes []string `json:"changes,omitempty"`
}

// Propose stores a proposal and asks the person: an approval incident opens
// on it and is announced like any other.
func (e *Engine) Propose(ctx context.Context, p *core.Proposal, ask ApprovalData) error {
	now := e.stamp()
	p.State = core.ProposalPending
	p.CreatedAt, p.UpdatedAt, p.ExpiresAt = now, now, now.Add(core.ProposalLife)
	if err := e.store.SaveProposal(ctx, p); err != nil {
		return err
	}
	ask.Proposal, ask.Agent = p.ID, p.Agent.Name
	return e.judgeProposal(ctx, *p, &ask)
}

// Proposal loads one proposal.
func (e *Engine) Proposal(ctx context.Context, id string) (core.Proposal, error) {
	return e.store.Proposal(ctx, id)
}

// Proposals lists proposals.
func (e *Engine) Proposals(ctx context.Context, f store.ProposalFilter) ([]core.Proposal, error) {
	return e.store.Proposals(ctx, f)
}

// handledPrefix starts the reason a held message was dropped for because
// the agent it was held for dealt with the problem. The dashboard reads the
// agent's name after it.
const handledPrefix = "handled by "

// tellIfUntold tells the person of an open incident that nothing has told
// them of — an agent dealt with it in its hold and has now taken that back —
// unless they have had a hand in it themselves. Quiet hours still apply; the
// responder's hold does not: the agent had its turn.
func (e *Engine) tellIfUntold(ctx context.Context, inc *core.Incident) error {
	told, err := e.store.PeopleTold(ctx, inc.ID)
	if err != nil || told {
		return err
	}
	theirs, err := e.store.Events(ctx, store.EventFilter{IncidentID: inc.ID, ActorKind: core.ActorPerson, Limit: 1})
	if err != nil || len(theirs) > 0 {
		return err
	}
	sub := subjectOf(*inc)
	if inc.SubjectType == core.SubjectMeter {
		if m, err := e.store.Meter(ctx, inc.SubjectID); err == nil {
			sub.Muted = m.MutedUntil != nil && m.MutedUntil.After(e.now())
		}
	}
	s, err := e.store.Settings(ctx)
	if err != nil {
		return err
	}
	channels, err := e.store.Channels(ctx)
	if err != nil {
		return err
	}
	people := map[string]bool{}
	for _, ch := range channels {
		if ch.Enabled && !ch.ForAgent() && ch.Wants(core.TopicOf(inc.Kind), inc.Severity) {
			people[ch.ID] = true
		}
	}
	if len(people) > 0 {
		e.announceAs(ctx, inc, core.EventOpened, sub, s, people, core.Actor{}, "")
	}
	return nil
}

// ErrDecided is the answer to deciding a proposal someone else decided
// first. The proposal passed in is then updated to how it was decided.
var ErrDecided = errors.New("this proposal was already decided")

// Decide closes a proposal: approved and carried out (or failed), rejected,
// withdrawn or expired. The approval incident on it resolves without a
// message — whoever decided knows. Only a pending proposal can be decided,
// and only once, however many try at the same moment.
func (e *Engine) Decide(ctx context.Context, p *core.Proposal, state string, by core.Actor, note string) error {
	return e.settle(ctx, p, core.ProposalPending, state, by, note)
}

// FailApproved ends an approved proposal as failed: the change that reaches
// outside QuotaPulse — and so was approved before it was made — did not work.
func (e *Engine) FailApproved(ctx context.Context, p *core.Proposal, why string) error {
	by := core.System
	if p.DecidedBy != nil {
		by = *p.DecidedBy
	}
	next := *p
	next.Error = why
	if err := e.settle(ctx, &next, core.ProposalApproved, core.ProposalFailed, by, p.DecisionNote); err != nil {
		*p = next
		return err
	}
	*p = next
	return nil
}

// SetProposalResult keeps what a carried-out proposal answered.
func (e *Engine) SetProposalResult(ctx context.Context, p *core.Proposal, result json.RawMessage) error {
	next := *p
	next.Result, next.UpdatedAt = result, e.stamp()
	if err := e.store.DecideProposal(ctx, next, p.State); err != nil {
		return err
	}
	*p = next
	return nil
}

func (e *Engine) settle(ctx context.Context, p *core.Proposal, from, to string, by core.Actor, note string) error {
	if p.State != from {
		return fmt.Errorf("%w: it is %s", ErrDecided, p.State)
	}
	now := e.stamp()
	ref := by.Ref()
	next := *p
	next.State, next.DecidedBy, next.DecidedAt, next.DecisionNote, next.UpdatedAt = to, &ref, &now, strings.TrimSpace(note), now
	switch err := e.store.DecideProposal(ctx, next, from); {
	case errors.Is(err, store.ErrStale):
		if fresh, err := e.store.Proposal(ctx, p.ID); err == nil {
			*p = fresh
		}
		return fmt.Errorf("%w: it is %s", ErrDecided, p.State)
	case err != nil:
		return err
	}
	*p = next
	return e.judgeProposal(ctx, *p, nil)
}

// judgeProposal keeps the approval incident in line with the proposal: open
// while it waits, resolved once it is decided.
func (e *Engine) judgeProposal(ctx context.Context, p core.Proposal, ask *ApprovalData) error {
	s, err := e.store.Settings(ctx)
	if err != nil {
		return err
	}
	var conds []condition
	if p.Open() && ask != nil {
		conds = append(conds, condition{Kind: core.IncidentApproval, Severity: core.Warning, Data: toMap(ask)})
	}
	defer e.lock(ctx)()
	sub := subject{Type: core.SubjectProposal, ID: p.ID, Title: p.Agent.Name}
	changed, err := e.reconcile(ctx, sub, []string{core.IncidentApproval}, conds, nil, s)
	if changed {
		e.changed(ctx, ChangedIncidents)
	}
	return err
}

// ExpireProposals closes the proposals nobody decided on in time.
func (e *Engine) ExpireProposals(ctx context.Context) error {
	pending, err := e.store.Proposals(ctx, store.ProposalFilter{State: core.ProposalPending, Limit: 500})
	if err != nil {
		return err
	}
	now := e.now()
	for _, p := range pending {
		if now.Before(p.ExpiresAt) {
			continue
		}
		err := e.Atomic(ctx, func(ctx context.Context) error {
			if err := e.Decide(ctx, &p, core.ProposalExpired, core.System, ""); err != nil {
				return err
			}
			_, err := e.Record(ctx, core.Event{
				Type: core.EventProposalExpired, SubjectType: core.SubjectProposal, SubjectID: p.ID,
				SubjectName: p.SubjectName, Data: e.proposalData(ctx, p),
			})
			return err
		})
		// The person may have decided it since the list was read.
		if err != nil && !errors.Is(err, ErrDecided) {
			return err
		}
	}
	return nil
}

// withdrawFor closes the proposals a removed agent was waiting on: nobody
// is left to carry them out for.
func (e *Engine) withdrawFor(ctx context.Context, a core.Agent) error {
	pending, err := e.store.Proposals(ctx, store.ProposalFilter{State: core.ProposalPending, AgentID: a.ID, Limit: 500})
	if err != nil {
		return err
	}
	for _, p := range pending {
		if err := e.Decide(ctx, &p, core.ProposalWithdrawn, core.System, "the agent was removed"); err != nil {
			return err
		}
		if _, err := e.Record(ctx, core.Event{
			Type: core.EventProposalWithdrawn, SubjectType: core.SubjectProposal, SubjectID: p.ID,
			SubjectName: p.SubjectName, Note: "the agent was removed", Data: e.proposalData(ctx, p),
		}); err != nil {
			return err
		}
	}
	return nil
}

// proposalData is what a log entry about a proposal QuotaPulse closed itself
// says of it: the operation in words, as its approval incident put them.
func (e *Engine) proposalData(ctx context.Context, p core.Proposal) map[string]any {
	data := map[string]any{"op": p.Op, "agent": p.Agent.Name, "subject": p.SubjectName, "state": p.State}
	asks, err := e.store.Incidents(ctx, store.IncidentFilter{SubjectType: core.SubjectProposal, SubjectID: p.ID, Limit: 1})
	if err == nil && len(asks) > 0 {
		for _, key := range []string{"title", "title_zh"} {
			if v, ok := asks[0].Data[key].(string); ok && v != "" {
				data[key] = v
			}
		}
	}
	return data
}
