package ops

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/itswl/quotapulse/internal/core"
	"github.com/itswl/quotapulse/internal/store"
)

// The work: what needs doing, who is doing it, and what happened. An agent
// works QuotaPulse in a loop — whoami once; inbox for what is its own; the
// incidents in it, each looked at with get_incident and dealt with; changes,
// to sleep until something happens — and the person sees the same incidents
// in the dashboard, with who owns them and what was said.

// ---------- inbox ----------

type inboxIn struct{}

type inboxOut struct {
	Context
	For      string     `json:"for" jsonschema:"whose inbox this is"`
	Assigned []Incident `json:"assigned" jsonschema:"open incidents that are yours to handle, oldest first"`
	// Unassigned is shown to the first responder: what nobody owns is its
	// to take.
	Unassigned []Incident `json:"unassigned,omitempty" jsonschema:"open incidents nobody owns; as the first responder you may take them"`
	// Asks are what agents asked the person to decide.
	Asks []ProposalView `json:"asks,omitempty" jsonschema:"for the person: changes agents asked for, waiting for a decision"`
	// Proposals are an agent's own, waiting or decided this week.
	Proposals []ProposalView `json:"proposals,omitempty" jsonschema:"for an agent: your own proposals, waiting or decided in the last seven days"`
	Next      string         `json:"next" jsonschema:"what to do now, in a sentence"`
}

func (o *Ops) inbox(ctx context.Context, c *Call, _ inboxIn) (inboxOut, error) {
	settings, err := o.e.Settings(ctx)
	if err != nil {
		return inboxOut{}, err
	}
	l := c.l()
	out := inboxOut{Context: o.contextOf(c, settings), For: actorName(c.Actor, c.Principal, l), Assigned: []Incident{}}
	work, err := o.e.MyWork(ctx, c.Actor)
	if err != nil {
		return out, err
	}
	for _, inc := range work {
		v, err := o.e.IncidentView(ctx, inc, c.Lang)
		if err != nil {
			return out, err
		}
		out.Assigned = append(out.Assigned, incidentOf(v))
	}
	if c.Principal.IsPerson() {
		pending, err := o.e.Proposals(ctx, store.ProposalFilter{State: core.ProposalPending, Limit: 100})
		if err != nil {
			return out, err
		}
		for _, p := range pending {
			out.Asks = append(out.Asks, o.proposalView(ctx, c, p))
		}
	} else {
		if settings.Responder.Agent == c.Actor.ID {
			open, err := o.e.Store().OpenIncidents(ctx)
			if err != nil {
				return out, err
			}
			for _, inc := range open {
				if inc.Assignee == nil && core.RespondsTo(inc.Kind) {
					v, err := o.e.IncidentView(ctx, inc, c.Lang)
					if err != nil {
						return out, err
					}
					out.Unassigned = append(out.Unassigned, incidentOf(v))
				}
			}
		}
		mine, err := o.e.Proposals(ctx, store.ProposalFilter{AgentID: c.Actor.ID, Limit: 50})
		if err != nil {
			return out, err
		}
		week := o.e.Now().Add(-7 * 24 * time.Hour)
		for _, p := range mine {
			if p.Open() || (p.DecidedAt != nil && p.DecidedAt.After(week)) {
				out.Proposals = append(out.Proposals, o.proposalView(ctx, c, p))
			}
		}
	}
	switch {
	case len(out.Assigned) > 0:
		yours := "One problem is yours."
		if n := len(out.Assigned); n > 1 {
			yours = fmt.Sprintf("%d problems are yours. Start with the oldest.", n)
		}
		out.Next = l.Pick(
			yours+" get_incident shows its timeline and what can be done about it.",
			fmt.Sprintf("有 %d 个问题归你处理，从最早的开始。get_incident 会给出经过和可做的操作。", len(out.Assigned)))
	case len(out.Asks) > 0:
		out.Next = l.Pick(count(len(out.Asks), "change waits", "changes wait")+" for your decision.", fmt.Sprintf("有 %d 项变更等你决定。", len(out.Asks)))
	case len(out.Unassigned) > 0:
		out.Next = l.Pick("Nothing is yours yet, but nobody owns these: take the ones you can handle with take_incident.",
			"目前没有归你的事件，但这些无人认领：能处理的就用 take_incident 接手。")
	default:
		out.Next = l.Pick("Nothing is waiting for you. Call changes with wait to sleep until something happens.",
			"没有等你处理的事。调用 changes 并带上 wait，可以等到有新情况再醒来。")
	}
	return out, nil
}

// ---------- the log ----------

type changesIn struct {
	After *int64   `json:"after,omitempty" jsonschema:"read on from this entry id; without it, an agent reads on from where its last call to changes left off, and the person from now"`
	Wait  int      `json:"wait,omitempty" jsonschema:"when nothing has happened yet, wait up to this many seconds for something to, 0-50; 0 answers at once"`
	Limit int      `json:"limit,omitempty" jsonschema:"at most this many entries, 1-200 (default 50)"`
	Types []string `json:"types,omitempty" jsonschema:"only entries of these types; one ending in a dot is a family: incident., proposal., date. A read with types leaves the place kept for you where it was, so what it leaves out is still news to a read without them"`
}

type changesOut struct {
	Context
	Events []Entry `json:"events" jsonschema:"what happened, oldest first"`
	Cursor int64   `json:"cursor" jsonschema:"where you are now: pass it as after to read on"`
	More   bool    `json:"more" jsonschema:"more has happened than was returned: call again right away"`
}

// maxWait keeps a long poll inside what MCP clients and proxies allow.
const maxWait = 50

func (o *Ops) changes(ctx context.Context, c *Call, in changesIn) (changesOut, error) {
	if in.Wait < 0 || in.Wait > maxWait {
		return changesOut{}, invalidf("wait must be between 0 and %d seconds", maxWait)
	}
	limit := in.Limit
	if limit == 0 {
		limit = 50
	}
	if limit < 1 || limit > 200 {
		return changesOut{}, invalidf("limit must be between 1 and 200")
	}
	settings, err := o.e.Settings(ctx)
	if err != nil {
		return changesOut{}, err
	}
	// Where to read from: what was asked, the agent's own place in the
	// log, or — for the person, who keeps none — the present.
	var after int64
	keep := false
	switch {
	case in.After != nil:
		after = *in.After
	case c.Principal.Agent != nil:
		a, err := o.e.Agent(ctx, c.Principal.Agent.ID)
		if err != nil {
			return changesOut{}, err
		}
		// Only a read of everything moves the agent's place: one that picked
		// some types would skip the rest for good.
		after, keep = a.Cursor, len(in.Types) == 0
	default:
		if after, err = o.e.LastEventID(ctx); err != nil {
			return changesOut{}, err
		}
	}
	deadline := time.Now().Add(time.Duration(in.Wait) * time.Second)
	out := changesOut{Context: o.contextOf(c, settings), Events: []Entry{}, Cursor: after}
	for {
		woken := o.e.Logged()
		last, err := o.e.LastEventID(ctx)
		if err != nil {
			return out, err
		}
		events, err := o.e.Events(ctx, store.EventFilter{Forward: true, After: after, UpTo: last, Types: in.Types, Limit: limit + 1})
		if err != nil {
			return out, err
		}
		if len(events) > limit {
			events, out.More = events[:limit], true
		}
		if len(events) > 0 {
			out.Events, _ = o.entries(ctx, c, events)
			out.Cursor = events[len(events)-1].ID
			break
		}
		// Nothing that was asked for: everything up to last has been seen.
		out.Cursor = max(after, last)
		after = out.Cursor
		wait := time.Until(deadline)
		if wait <= 0 {
			break
		}
		timer := time.NewTimer(wait)
		select {
		case <-woken:
			timer.Stop()
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return out, ctx.Err()
		}
	}
	if keep {
		if err := o.e.SetCursor(ctx, c.Principal.Agent.ID, out.Cursor); err != nil {
			return out, err
		}
	}
	out.Now = o.e.Now().UTC()
	return out, nil
}

type listActivityIn struct {
	Before      int64    `json:"before,omitempty" jsonschema:"page back: only entries older than this id"`
	Limit       int      `json:"limit,omitempty" jsonschema:"at most this many entries, 1-200 (default 50)"`
	Types       []string `json:"types,omitempty" jsonschema:"only entries of these types; one ending in a dot is a family: incident., proposal., date."`
	Actor       string   `json:"actor,omitempty" jsonschema:"only what was done by: person, agents, system, or one agent by name or id"`
	Incident    string   `json:"incident,omitempty" jsonschema:"only what happened to one incident, by id"`
	SubjectType string   `json:"subject_type,omitempty" jsonschema:"only entries about this kind of thing: meter, account, reminder, channel, incident, proposal, agent, provider, settings"`
	SubjectID   string   `json:"subject_id,omitempty" jsonschema:"only entries about this one thing, by id"`
}

type listActivityOut struct {
	Context
	Events []Entry `json:"events" jsonschema:"newest first"`
	More   bool    `json:"more" jsonschema:"there is more further back: pass the last id as before"`
}

func (o *Ops) listActivity(ctx context.Context, c *Call, in listActivityIn) (listActivityOut, error) {
	limit := in.Limit
	if limit == 0 {
		limit = 50
	}
	if limit < 1 || limit > 200 {
		return listActivityOut{}, invalidf("limit must be between 1 and 200")
	}
	filter := store.EventFilter{
		Before: in.Before, Types: in.Types, IncidentID: strings.TrimSpace(in.Incident),
		SubjectType: in.SubjectType, SubjectID: strings.TrimSpace(in.SubjectID), Limit: limit + 1,
	}
	switch actor := strings.TrimSpace(in.Actor); strings.ToLower(actor) {
	case "":
	case "person", "owner":
		filter.ActorKind = core.ActorPerson
	case "agents", "agent":
		filter.ActorKind = core.ActorAgent
	case "system":
		filter.ActorKind = core.ActorSystem
	default:
		a, err := o.findAgent(ctx, c, actor)
		if err != nil {
			return listActivityOut{}, err
		}
		filter.ActorKind, filter.ActorID = core.ActorAgent, a.ID
	}
	// Read newest first, even for one incident: this is a history page.
	if filter.IncidentID != "" && filter.Before == 0 {
		last, err := o.e.LastEventID(ctx)
		if err != nil {
			return listActivityOut{}, err
		}
		filter.Before = last + 1
	}
	settings, err := o.e.Settings(ctx)
	if err != nil {
		return listActivityOut{}, err
	}
	events, err := o.e.Events(ctx, filter)
	if err != nil {
		return listActivityOut{}, err
	}
	out := listActivityOut{Context: o.contextOf(c, settings)}
	if len(events) > limit {
		events, out.More = events[:limit], true
	}
	out.Events, _ = o.entries(ctx, c, events)
	return out, nil
}

// ---------- one incident ----------

type incidentRefIn struct {
	Incident string `json:"incident" jsonschema:"the incident's id, from attention, inbox or list_incidents"`
}

type getIncidentOut struct {
	Context
	Incident Incident `json:"incident"`
	// Timeline is what happened, oldest first: the incident opening, who
	// took it, notes, the messages sent about it.
	Timeline []Entry `json:"timeline" jsonschema:"what happened to it, oldest first: who took it, what they noted, what was sent and to whom"`
	Meter    *Meter  `json:"meter,omitempty" jsonschema:"the meter it is about, when it is about one"`
	Date     *Date   `json:"date,omitempty" jsonschema:"the date it is about, when it is about one"`
	// Proposal is the change asked for, on an approval incident.
	Proposal *ProposalView `json:"proposal,omitempty"`
	// Can lists what the caller can do about it now, by operation name.
	Can []string `json:"can" jsonschema:"what you can do about it now, by operation name"`
}

func (o *Ops) getIncident(ctx context.Context, c *Call, in incidentRefIn) (getIncidentOut, error) {
	view, inc, err := o.incidentView(ctx, c, strings.TrimSpace(in.Incident))
	if err != nil {
		return getIncidentOut{}, err
	}
	settings, err := o.e.Settings(ctx)
	if err != nil {
		return getIncidentOut{}, err
	}
	out := getIncidentOut{Context: o.contextOf(c, settings), Incident: incidentOf(view), Can: []string{}}
	if out.Timeline, err = o.timeline(ctx, c, inc); err != nil {
		return out, err
	}
	switch inc.SubjectType {
	case core.SubjectMeter:
		if v, err := o.e.MeterView(ctx, inc.SubjectID, c.Lang); err == nil {
			m := meterOf(v, c.l(), o.e.Now())
			out.Meter = &m
		}
	case core.SubjectReminder:
		if v, err := o.e.ReminderView(ctx, inc.SubjectID, c.Lang); err == nil {
			d := o.dateOf(c, v)
			out.Date = &d
		}
	case core.SubjectProposal:
		if p, err := o.e.Proposal(ctx, inc.SubjectID); err == nil {
			pv := o.proposalView(ctx, c, p)
			out.Proposal = &pv
		}
	}
	out.Can = o.affordances(c, inc)
	return out, nil
}

// affordances lists what the caller could do about an incident now.
func (o *Ops) affordances(c *Call, inc core.Incident) []string {
	if inc.State != core.StateOpen {
		return []string{}
	}
	var names []string
	if inc.Kind == core.IncidentApproval {
		names = append(names, "approve_proposal", "reject_proposal", "withdraw_proposal")
	} else {
		mine := inc.Assignee != nil && inc.Assignee.Same(c.Actor)
		if inc.AckedAt == nil {
			names = append(names, "acknowledge")
		} else {
			names = append(names, "unacknowledge")
		}
		if !mine {
			names = append(names, "take_incident")
		}
		names = append(names, "assign_incident", "note_incident")
		if !c.Principal.IsPerson() {
			names = append(names, "hand_over")
		}
		switch inc.SubjectType {
		case core.SubjectMeter:
			names = append(names, "mute_meter", "update_meter", "sample_now")
		case core.SubjectAccount:
			names = append(names, "sample_now", "update_account", "test_account")
		case core.SubjectReminder:
			names = append(names, "complete_date", "snooze_date")
		case core.SubjectChannel:
			names = append(names, "test_channel", "update_channel")
		}
	}
	out := []string{}
	for _, name := range names {
		if op, ok := o.byName[name]; ok && c.Principal.GrantFor(op) != Denied {
			out = append(out, name)
		}
	}
	return out
}

type incidentOut struct {
	Context
	Incident Incident `json:"incident"`
}

func (o *Ops) incidentResult(ctx context.Context, c *Call, inc core.Incident) (incidentOut, error) {
	settings, err := o.e.Settings(ctx)
	if err != nil {
		return incidentOut{}, err
	}
	v, err := o.e.IncidentView(ctx, inc, c.Lang)
	if err != nil {
		return incidentOut{}, err
	}
	return incidentOut{Context: o.contextOf(c, settings), Incident: incidentOf(v)}, nil
}

// incidentFor loads an incident and ties the call to it.
func (o *Ops) incidentFor(ctx context.Context, c *Call, ref string) (core.Incident, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return core.Incident{}, invalidf("incident is required: an id from attention, inbox or list_incidents")
	}
	inc, err := o.e.Store().Incident(ctx, ref)
	if errors.Is(err, store.ErrNotFound) {
		return inc, notFound("incident", ref, "incident ids come from attention, inbox and list_incidents")
	}
	if err != nil {
		return inc, err
	}
	c.AboutIncident(inc)
	return inc, nil
}

func (o *Ops) acknowledge(ctx context.Context, c *Call, in incidentRefIn) (incidentOut, error) {
	return o.setAcknowledged(ctx, c, in, true)
}

func (o *Ops) unacknowledge(ctx context.Context, c *Call, in incidentRefIn) (incidentOut, error) {
	return o.setAcknowledged(ctx, c, in, false)
}

func (o *Ops) setAcknowledged(ctx context.Context, c *Call, in incidentRefIn, acked bool) (incidentOut, error) {
	if _, err := o.incidentFor(ctx, c, in.Incident); err != nil {
		return incidentOut{}, err
	}
	inc, err := o.e.Ack(ctx, strings.TrimSpace(in.Incident), acked, c.Actor)
	if err != nil {
		return incidentOut{}, err
	}
	return o.incidentResult(ctx, c, inc)
}

func (o *Ops) takeIncident(ctx context.Context, c *Call, in incidentRefIn) (incidentOut, error) {
	if c.Principal.Agent != nil && c.Principal.Agent.Kind != core.AgentKindAgent {
		return incidentOut{}, invalidf("%s is an integration; only an agent can own an incident", c.Actor.Name)
	}
	if _, err := o.incidentFor(ctx, c, in.Incident); err != nil {
		return incidentOut{}, err
	}
	inc, err := o.e.Assign(ctx, strings.TrimSpace(in.Incident), c.Actor, c.Actor, c.Reason)
	if err != nil {
		return incidentOut{}, err
	}
	c.Note("to", inc.Assignee)
	return o.incidentResult(ctx, c, inc)
}

type assignIncidentIn struct {
	Incident string `json:"incident" jsonschema:"the incident's id"`
	To       string `json:"to" jsonschema:"who gets it: person, an agent's name or id, or nobody"`
}

func (o *Ops) assignIncident(ctx context.Context, c *Call, in assignIncidentIn) (incidentOut, error) {
	if _, err := o.incidentFor(ctx, c, in.Incident); err != nil {
		return incidentOut{}, err
	}
	var to core.Actor
	switch ref := strings.TrimSpace(in.To); strings.ToLower(ref) {
	case "":
		return incidentOut{}, invalidf("to is required: person, an agent's name or id, or nobody")
	case "nobody", "none":
	case "person", "owner", "me":
		if strings.EqualFold(ref, "me") && !c.Principal.IsPerson() {
			to = c.Actor
		} else {
			to = core.Owner("")
		}
	default:
		a, err := o.findAgent(ctx, c, ref)
		if err != nil {
			return incidentOut{}, err
		}
		to = a.Actor("")
	}
	inc, err := o.e.Assign(ctx, strings.TrimSpace(in.Incident), to, c.Actor, c.Reason)
	if err != nil {
		return incidentOut{}, err
	}
	c.Note("to", inc.Assignee)
	return o.incidentResult(ctx, c, inc)
}

type handOverIn struct {
	Incident string `json:"incident" jsonschema:"the incident's id"`
	Note     string `json:"note" jsonschema:"what the person needs to know: what you found, what you tried, what they must do. It is the first thing they read"`
}

func (o *Ops) handOver(ctx context.Context, c *Call, in handOverIn) (incidentOut, error) {
	if _, err := o.incidentFor(ctx, c, in.Incident); err != nil {
		return incidentOut{}, err
	}
	inc, err := o.e.HandOver(ctx, strings.TrimSpace(in.Incident), c.Actor, in.Note)
	if err != nil {
		return incidentOut{}, err
	}
	c.Reason = strings.TrimSpace(in.Note)
	return o.incidentResult(ctx, c, inc)
}

type noteIncidentIn struct {
	Incident string `json:"incident" jsonschema:"the incident's id"`
	Text     string `json:"text" jsonschema:"the note: what you found or did, for whoever looks at it next"`
}

func (o *Ops) noteIncident(ctx context.Context, c *Call, in noteIncidentIn) (incidentOut, error) {
	text := strings.TrimSpace(in.Text)
	if text == "" {
		return incidentOut{}, invalidf("text is required")
	}
	if len([]rune(text)) > 2000 {
		return incidentOut{}, invalidf("a note is at most 2000 characters")
	}
	inc, err := o.incidentFor(ctx, c, in.Incident)
	if err != nil {
		return incidentOut{}, err
	}
	c.Reason = text
	return o.incidentResult(ctx, c, inc)
}
