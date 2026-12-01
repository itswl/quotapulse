package ops

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/itswl/quotapulse/internal/core"
	"github.com/itswl/quotapulse/internal/engine"
	"github.com/itswl/quotapulse/internal/i18n"
	"github.com/itswl/quotapulse/internal/store"
)

// The log, as people and agents read it: each entry told in a sentence, in
// the reader's language, naming who did it — "You" to the person, a name to
// an agent.

// Entry is one entry in the log.
type Entry struct {
	ID    int64      `json:"id" jsonschema:"the entry's place in the log; pass the last one you have as after to read on"`
	At    time.Time  `json:"at"`
	Type  string     `json:"type" jsonschema:"what happened: incident.opened, incident.acknowledged, date.completed, proposal.approved, …"`
	Actor core.Actor `json:"actor" jsonschema:"who did it: kind person, agent or system, with id and name"`
	// By is the actor's name as the reader should see it.
	By      string        `json:"by" jsonschema:"who did it, as a name to show"`
	Summary string        `json:"summary" jsonschema:"what happened, in a sentence"`
	Subject *EntrySubject `json:"subject,omitempty" jsonschema:"what it was about"`
	// IncidentID ties the entry to an incident's timeline.
	IncidentID string `json:"incident_id,omitempty"`
	// Note is what the actor said: a reason, a note for whoever comes next.
	Note    string         `json:"note,omitempty" jsonschema:"what they said: why they did it, or a note left for whoever comes next"`
	Changes []Change       `json:"changes,omitempty" jsonschema:"each field the change changed, before and after"`
	Data    map[string]any `json:"data,omitempty"`
}

// EntrySubject is what an entry is about, and its name at the time.
type EntrySubject struct {
	Type string `json:"type" jsonschema:"meter, account, reminder, channel, incident, proposal, agent, provider, settings or system"`
	ID   string `json:"id,omitempty"`
	Name string `json:"name,omitempty"`
}

// entries tells a run of log entries.
func (o *Ops) entries(ctx context.Context, c *Call, events []core.Event) ([]Entry, error) {
	out := make([]Entry, 0, len(events))
	for _, ev := range events {
		out = append(out, o.entry(ctx, c, ev))
	}
	return out, nil
}

// entry tells one log entry.
func (o *Ops) entry(ctx context.Context, c *Call, ev core.Event) Entry {
	l := c.l()
	out := Entry{
		ID: ev.ID, At: ev.At, Type: ev.Type, Actor: ev.Actor, By: actorName(ev.Actor, c.Principal, l),
		IncidentID: ev.IncidentID, Note: ev.Note,
	}
	if ev.SubjectType != "" {
		out.Subject = &EntrySubject{Type: ev.SubjectType, ID: ev.SubjectID, Name: ev.SubjectName}
	}
	data := map[string]any{}
	for k, v := range ev.Data {
		switch k {
		case "changes":
			raw, _ := json.Marshal(v)
			_ = json.Unmarshal(raw, &out.Changes)
		case "incident", "facts", "op":
		default:
			data[k] = v
		}
	}
	if len(data) > 0 {
		out.Data = data
	}
	out.Summary = o.summarize(ctx, c, ev, out.By)
	return out
}

// headlineOf is the headline of the incident an entry is about, as it was
// then.
func (o *Ops) headlineOf(ctx context.Context, c *Call, ev core.Event) string {
	facts := ev.Data
	if nested, ok := ev.Data["incident"].(map[string]any); ok {
		facts = nested
	}
	inc := core.Incident{ID: ev.IncidentID, Title: ev.SubjectName, State: core.StateOpen, Data: map[string]any{}}
	inc.Kind, _ = facts["kind"].(string)
	inc.Reason, _ = facts["reason"].(string)
	severity, _ := facts["severity"].(string)
	inc.Severity = core.Severity(severity)
	inc.SubjectType, _ = facts["subject_type"].(string)
	if inc.SubjectType == "" {
		inc.SubjectType = ev.SubjectType
	}
	if m, ok := facts["facts"].(map[string]any); ok {
		inc.Data = m
	}
	if inc.Kind == "" {
		return ev.SubjectName
	}
	view, err := o.e.IncidentView(ctx, inc, c.Lang)
	if err != nil || view.Headline == "" {
		return ev.SubjectName
	}
	return view.Headline
}

// summarize tells what an entry records, in a sentence.
func (o *Ops) summarize(ctx context.Context, c *Call, ev core.Event, by string) string {
	l := c.l()
	switch ev.Type {
	case core.EventIncidentOpened:
		return o.headlineOf(ctx, c, ev)
	case core.EventIncidentEscalated:
		return l.Pick("Worse: ", "加重：") + o.headlineOf(ctx, c, ev)
	case core.EventIncidentResolved:
		return l.Pick("Resolved: ", "已解决：") + o.headlineOf(ctx, c, ev)
	case core.EventIncidentAcknowledged:
		return by + l.Pick(" acknowledged: ", " 确认了：") + o.headlineOf(ctx, c, ev)
	case core.EventIncidentUnacknowledged:
		return by + l.Pick(" took back an acknowledgement: ", " 撤回了确认：") + o.headlineOf(ctx, c, ev)
	case core.EventIncidentAssigned:
		to := assignedTo(ev, c.Principal, l)
		switch {
		case ev.Data["responder"] == true:
			return l.Pick("Given to "+to+" to answer first: ", "交给 "+to+" 先处理：") + o.headlineOf(ctx, c, ev)
		case to == "":
			return by + l.Pick(" let go of: ", " 放下了：") + o.headlineOf(ctx, c, ev)
		case isTaker(ev):
			return by + l.Pick(" took: ", " 接手了：") + o.headlineOf(ctx, c, ev)
		}
		return by + l.Pick(" gave this to "+to+": ", " 交给了 "+to+"：") + o.headlineOf(ctx, c, ev)
	case core.EventIncidentHandedOver:
		person := l.Pick("the owner", "用户")
		if c.Principal.IsPerson() {
			person = l.Pick("you", "你")
		}
		return by + l.Pick(" handed this to "+person+": ", " 转交给"+person+"：") + o.headlineOf(ctx, c, ev)
	case core.EventIncidentNoted:
		return by + l.Pick(" noted on: ", " 留言：") + o.headlineOf(ctx, c, ev)
	case core.EventProposalCreated:
		return by + l.Pick(" asks: ", " 请求：") + proposalWhat(ev, l)
	case core.EventProposalApproved:
		return by + l.Pick(" approved: ", " 批准了：") + proposalWhat(ev, l)
	case core.EventProposalFailed:
		return l.Pick("Approved, but it failed: ", "已批准，但没能完成：") + proposalWhat(ev, l)
	case core.EventProposalRejected:
		return by + l.Pick(" rejected: ", " 驳回了：") + proposalWhat(ev, l)
	case core.EventProposalWithdrawn:
		return by + l.Pick(" withdrew: ", " 撤回了：") + proposalWhat(ev, l)
	case core.EventProposalExpired:
		return l.Pick("Nobody decided in time: ", "无人处理，已过期：") + proposalWhat(ev, l)
	}
	// Every other change says who, what, and on what.
	title := ev.Type
	if name, ok := ev.Data["op"].(string); ok {
		if op, ok := o.byName[name]; ok {
			title = l.Pick(op.Title, op.TitleZH)
		}
	}
	out := by + i18n.Sep + title
	if ev.SubjectName != "" {
		out += i18n.Sep + ev.SubjectName
	}
	if ev.Data["approved"] == true {
		out += l.Pick(" (approved)", "（已批准）")
	}
	return out
}

// assignedTo names who an incident was given to, to the reader.
func assignedTo(ev core.Event, reader Principal, l i18n.Lang) string {
	to, ok := ev.Data["to"].(map[string]any)
	if !ok {
		return ""
	}
	kind, _ := to["kind"].(string)
	id, _ := to["id"].(string)
	name, _ := to["name"].(string)
	return actorName(core.Actor{Kind: kind, ID: id, Name: name}, reader, l)
}

func isTaker(ev core.Event) bool {
	to, ok := ev.Data["to"].(map[string]any)
	if !ok {
		return false
	}
	return to["kind"] == ev.Actor.Kind && to["id"] == ev.Actor.ID
}

// proposalWhat is what a proposal asks for, in words.
func proposalWhat(ev core.Event, l i18n.Lang) string {
	title, _ := ev.Data["title"].(string)
	titleZH, _ := ev.Data["title_zh"].(string)
	what := l.Pick(title, orText(titleZH, title))
	if what == "" {
		what, _ = ev.Data["op"].(string)
	}
	if subject, _ := ev.Data["subject"].(string); subject != "" {
		what += i18n.Sep + subject
	}
	return what
}

func orText(text, fallback string) string {
	if text == "" {
		return fallback
	}
	return text
}

// ---------- what a call is about, before and after ----------

// subjectView is what a call is about, as an agent would read it: compared
// before and after a change, it says what the change changed. It reports
// false when there is no such thing, or not yet, or no longer.
func (o *Ops) subjectView(ctx context.Context, c *Call, ref subjectRef) (map[string]any, bool) {
	var view any
	switch ref.Type {
	case core.SubjectMeter:
		v, err := o.e.MeterView(ctx, ref.ID, c.Lang)
		if err != nil {
			return nil, false
		}
		m := meterOf(v, c.l(), o.e.Now())
		m.Summary = ""
		// Its rules are what a change to a meter most often is; the
		// agent's view of a meter leaves them to get_meter.
		with := asMap(m)
		if with != nil {
			with["rules"] = asMap(v.Rules)
		}
		return with, with != nil
	case core.SubjectReminder:
		v, err := o.e.ReminderView(ctx, ref.ID, c.Lang)
		if err != nil {
			return nil, false
		}
		view = o.dateOf(c, v)
	case core.SubjectAccount:
		v, err := o.e.AccountView(ctx, ref.ID, c.Lang)
		if err != nil {
			return nil, false
		}
		view = accountOf(v)
	case core.SubjectChannel:
		channels, err := o.e.Channels(ctx, c.Lang)
		if err != nil {
			return nil, false
		}
		for _, ch := range channels {
			if ch.ID == ref.ID {
				ch.Health = store.ChannelHealth{}
				view = ch
			}
		}
	case core.SubjectAgent:
		a, err := o.e.Agent(ctx, ref.ID)
		if err != nil {
			return nil, false
		}
		view = agentViewOf(a, false, 0)
	case core.SubjectSettings:
		s, err := o.e.Settings(ctx)
		if err != nil {
			return nil, false
		}
		view = s
	case core.SubjectProvider:
		def, err := o.e.Store().CustomProvider(ctx, ref.ID)
		if err != nil {
			return nil, false
		}
		view = def
	case core.SubjectIncident:
		inc, err := o.e.Store().Incident(ctx, ref.ID)
		if err != nil {
			return nil, false
		}
		v, err := o.e.IncidentView(ctx, inc, c.Lang)
		if err != nil {
			return nil, false
		}
		view = incidentOf(v)
	case core.SubjectProposal:
		p, err := o.e.Proposal(ctx, ref.ID)
		if err != nil {
			return nil, false
		}
		view = map[string]any{"state": p.State, "decided_by": p.DecidedBy, "decision_note": p.DecisionNote}
	}
	if view == nil {
		return nil, false
	}
	m := asMap(view)
	return m, m != nil
}

// timeline is an incident's story: the log entries about it, and what was
// sent about it, in the order it happened.
func (o *Ops) timeline(ctx context.Context, c *Call, inc core.Incident) ([]Entry, error) {
	filter := store.EventFilter{IncidentID: inc.ID, Limit: 500}
	if inc.Kind == core.IncidentApproval {
		// An approval's story is its proposal's: asked, decided.
		filter = store.EventFilter{Forward: true, SubjectType: core.SubjectProposal, SubjectID: inc.SubjectID, Limit: 500}
	}
	events, err := o.e.Events(ctx, filter)
	if err != nil {
		return nil, err
	}
	entries, err := o.entries(ctx, c, events)
	if err != nil {
		return nil, err
	}
	deliveries, err := o.e.Deliveries(ctx, store.DeliveryFilter{IncidentID: inc.ID, Limit: 200})
	if err != nil {
		return nil, err
	}
	l := c.l()
	for _, d := range deliveries {
		at := d.CreatedAt
		if d.SentAt != nil {
			at = *d.SentAt
		}
		entry := Entry{
			At: at, Type: "notification." + d.Status, Actor: core.System, By: "QuotaPulse",
			Subject: &EntrySubject{Type: core.SubjectChannel, ID: d.ChannelID, Name: d.Channel}, IncidentID: inc.ID,
			Data: map[string]any{"delivery": d.ID, "event": d.Event},
		}
		switch d.Status {
		case core.DeliverySent:
			entry.Summary = l.Pick("Sent to ", "已发到 ") + d.Channel
		case core.DeliveryFailed:
			entry.Summary = l.Pick("Could not send to "+d.Channel+": ", "没能发到 "+d.Channel+"：") + d.LastError
		case core.DeliveryDropped:
			entry.Summary = l.Pick("Not sent to "+d.Channel+": ", "没有发到 "+d.Channel+"：") + whyNotSent(d.LastError, l)
		default:
			entry.Summary = l.Pick("Waiting to go to "+d.Channel, "等待发往 "+d.Channel)
			if d.HeldFor != "" {
				name := d.HeldFor
				if a, err := o.e.Agent(ctx, d.HeldFor); err == nil {
					name = a.Name
				}
				entry.Summary += l.Pick(fmt.Sprintf(", held for %s until %s", name, d.NotBefore.Format(time.RFC3339)),
					fmt.Sprintf("，为 %s 暂缓到 %s", name, d.NotBefore.Format(time.RFC3339)))
			}
		}
		entries = append(entries, entry)
	}
	sortEntries(entries)
	return entries, nil
}

func sortEntries(entries []Entry) {
	for i := 1; i < len(entries); i++ {
		for j := i; j > 0 && entries[j].At.Before(entries[j-1].At); j-- {
			entries[j], entries[j-1] = entries[j-1], entries[j]
		}
	}
}

// incidentView loads an incident told in words.
func (o *Ops) incidentView(ctx context.Context, c *Call, id string) (engine.IncidentView, core.Incident, error) {
	inc, err := o.e.Store().Incident(ctx, id)
	if err != nil {
		return engine.IncidentView{}, inc, notFound("incident", id, "incident ids come from attention, inbox and list_incidents")
	}
	v, err := o.e.IncidentView(ctx, inc, c.Lang)
	return v, inc, err
}

// whyNotSent says in the reader's language why a message did not go out,
// for the reasons QuotaPulse gives itself; a platform's own words are kept.
func whyNotSent(reason string, l i18n.Lang) string {
	switch {
	case reason == "muted: recorded, not sent":
		return l.Pick("notifications were muted", "通知已静音")
	case reason == "resolved before it was sent":
		return l.Pick("it was over before the message left", "消息发出前问题已解决")
	case reason == "the subject was removed":
		return l.Pick("what it was about was deleted", "相关内容已删除")
	case reason == "the channel was deleted", reason == "the channel is gone or disabled":
		return l.Pick("the channel is gone or off", "渠道已删除或停用")
	case reason == "handed over to the person":
		return l.Pick("the agent handed it over; its note went instead", "智能体转交了它，改为发出附带留言的消息")
	case strings.HasPrefix(reason, "handled by "):
		name := strings.TrimPrefix(reason, "handled by ")
		if i := strings.Index(name, ":"); i >= 0 {
			name = name[:i]
		}
		return l.Pick(name+" dealt with it first", name+" 先处理掉了")
	}
	return reason
}
