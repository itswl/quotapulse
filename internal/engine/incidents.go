package engine

import (
	"context"
	"encoding/json"
	"reflect"
	"time"

	"github.com/itswl/quotapulse/internal/core"
	"github.com/itswl/quotapulse/internal/store"
)

// subject is what an evaluation was about.
type subject struct {
	Type, ID string
	// Title is the subject's display name right now.
	Title string
	// Muted keeps incidents visible on the dashboard but says nothing about them.
	Muted bool
	// SkipChannel is never notified: when a channel is the thing that is
	// broken, it cannot carry the news of its own failure.
	SkipChannel string
}

// mutedReason is recorded on a delivery that was held back by mute mode.
const mutedReason = "muted: recorded, not sent"

// reconcile brings a subject's open incidents in line with its conditions.
//
// kinds are the incident kinds this evaluation is the authority on: an open
// incident of one of them with no matching condition is resolved. fresh
// carries up-to-date facts per kind, so that a recovery message reports the
// value now rather than the last bad one.
//
// The caller must hold e.mu.
func (e *Engine) reconcile(ctx context.Context, sub subject, kinds []string, conds []condition,
	fresh map[string]map[string]any, s core.Settings) (bool, error) {
	open, err := e.store.OpenIncidentsOf(ctx, sub.Type, sub.ID)
	if err != nil {
		return false, err
	}
	now := e.now().UTC().Truncate(time.Second)
	changed := false
	matched := map[string]bool{}

	for _, c := range conds {
		var existing *core.Incident
		for i := range open {
			if open[i].Kind == c.Kind && open[i].Dedup == c.Dedup {
				existing = &open[i]
			}
		}
		if existing == nil {
			inc := core.Incident{
				ID: core.NewID("inc"), SubjectType: sub.Type, SubjectID: sub.ID, Kind: c.Kind, Dedup: c.Dedup,
				Severity: c.Severity, State: core.StateOpen, Reason: c.Reason, Title: sub.Title, Data: c.Data,
				OpenedAt: now, UpdatedAt: now,
			}
			// The first responder owns what it answers first for, from the
			// start: the person's channels then hold back for it.
			responder, answers := core.Agent{}, false
			if core.RespondsTo(inc.Kind) {
				responder, answers = e.responder(ctx, s)
			}
			if answers {
				owner := responder.Actor("").Ref()
				inc.Assignee, inc.AssignedAt = &owner, &now
			}
			e.announce(ctx, &inc, core.EventOpened, sub, s)
			if err := e.store.SaveIncident(ctx, inc); err != nil {
				return changed, err
			}
			// An approval opening and closing is the proposal being made and
			// decided, which the log already says.
			if inc.Kind != core.IncidentApproval {
				e.record(ctx, incidentEvent(core.EventIncidentOpened, core.System, inc))
			}
			if answers {
				assigned := incidentEvent(core.EventIncidentAssigned, core.System, inc)
				assigned.Data["to"] = inc.Assignee
				assigned.Data["responder"] = true
				e.record(ctx, assigned)
			}
			e.log.Info("incident opened", "id", inc.ID, "subject", sub.Title, "kind", c.Kind, "reason", c.Reason, "severity", c.Severity)
			changed = true
			continue
		}

		matched[existing.ID] = true
		previous := *existing
		worse := c.Severity.Rank() > existing.Severity.Rank() ||
			(c.Severity == existing.Severity && reasonRank(c.Reason) > reasonRank(existing.Reason))
		moved := existing.Severity != c.Severity || existing.Reason != c.Reason ||
			existing.Title != sub.Title || !sameData(existing.Data, c.Data)
		existing.Severity, existing.Reason, existing.Data, existing.Title = c.Severity, c.Reason, c.Data, sub.Title

		announced := 0
		switch {
		case worse:
			// An acknowledgement covered the incident as it was. Now it is
			// something worse, and that is news again.
			from := map[string]any{"severity": string(previous.Severity), "reason": previous.Reason}
			existing.AckedAt, existing.AckedBy = nil, nil
			announced = e.announce(ctx, existing, core.EventEscalated, sub, s)
			escalated := incidentEvent(core.EventIncidentEscalated, core.System, *existing)
			escalated.Data["from"] = from
			e.record(ctx, escalated)
			e.log.Info("incident escalated", "id", existing.ID, "subject", sub.Title, "reason", c.Reason, "severity", c.Severity)
		case existing.NotifiedAt == nil:
			// Nobody has heard about it yet — it opened while muted, or
			// before any channel existed.
			announced = e.announce(ctx, existing, core.EventOpened, sub, s)
		case renotifyDue(*existing, s, now):
			announced = e.announce(ctx, existing, core.EventReminder, sub, s)
		}
		if moved || announced > 0 {
			existing.UpdatedAt = now
			if err := e.store.SaveIncident(ctx, *existing); err != nil {
				return changed, err
			}
			changed = true
		}
	}

	covered := map[string]bool{}
	for _, kind := range kinds {
		covered[kind] = true
	}
	for i := range open {
		inc := &open[i]
		if !covered[inc.Kind] || matched[inc.ID] {
			continue
		}
		if data, ok := fresh[inc.Kind]; ok {
			for key, value := range data {
				inc.Data[key] = value
			}
		}
		if err := e.resolve(ctx, inc, sub, s); err != nil {
			return changed, err
		}
		changed = true
	}
	return changed, nil
}

// renotifyDue reports whether an open incident is due for a nudge: it is
// critical, still holds, nobody acknowledged it, and the last message is a
// while ago.
//
// Only critical incidents nag. A warning is said once: if it gets worse it
// escalates, which is a message of its own, and until then repeating "six
// days left… five days left…" teaches people to stop reading.
func renotifyDue(inc core.Incident, s core.Settings, now time.Time) bool {
	if s.RenotifyHours <= 0 || inc.AckedAt != nil || inc.NotifiedAt == nil {
		return false
	}
	if inc.Severity != core.Critical || inc.Kind == core.IncidentDue {
		return false
	}
	return now.Sub(*inc.NotifiedAt) >= time.Duration(s.RenotifyHours)*time.Hour
}

// resolve closes an incident and, when someone was told it had opened, tells
// them it is over.
func (e *Engine) resolve(ctx context.Context, inc *core.Incident, sub subject, s core.Settings) error {
	now := e.now().UTC().Truncate(time.Second)
	inc.State, inc.ResolvedAt, inc.UpdatedAt = core.StateResolved, &now, now

	// A message still waiting in the outbox — held back by quiet hours —
	// would now announce a problem that no longer exists.
	if _, err := e.store.DropPendingFor(ctx, inc.ID, "resolved before it was sent"); err != nil {
		return err
	}
	// A date that passed and an approval that was decided are over, not
	// recovered: there is no good news to tell.
	if s.NotifyResolved && inc.Kind != core.IncidentDue && inc.Kind != core.IncidentApproval {
		told, err := e.toldChannels(ctx, inc.ID)
		if err != nil {
			return err
		}
		if len(told) > 0 {
			e.announceTo(ctx, inc, core.EventResolved, sub, s, told)
		}
	}
	e.log.Info("incident resolved", "id", inc.ID, "subject", inc.Title, "kind", inc.Kind)
	if err := e.store.SaveIncident(ctx, *inc); err != nil {
		return err
	}
	if inc.Kind != core.IncidentApproval {
		e.record(ctx, incidentEvent(core.EventIncidentResolved, core.System, *inc))
	}
	return nil
}

// toldChannels lists the channels that actually received a message about an
// incident. A recovery goes to them and nobody else: "it's fine again" means
// nothing to someone who never heard it was broken.
func (e *Engine) toldChannels(ctx context.Context, incidentID string) (map[string]bool, error) {
	deliveries, err := e.store.Deliveries(ctx, store.DeliveryFilter{IncidentID: incidentID, Limit: 500})
	if err != nil {
		return nil, err
	}
	told := map[string]bool{}
	for _, d := range deliveries {
		if d.Status == core.DeliverySent || (d.Status == core.DeliveryDropped && d.LastError == mutedReason) {
			told[d.ChannelID] = true
		}
	}
	return told, nil
}

// announce queues a message about an incident for every channel that wants
// it, and returns how many that was.
func (e *Engine) announce(ctx context.Context, inc *core.Incident, event string, sub subject, s core.Settings) int {
	return e.announceTo(ctx, inc, event, sub, s, nil)
}

// announceTo is announce restricted to a set of channels; nil means every
// channel that wants the incident's topic and severity.
func (e *Engine) announceTo(ctx context.Context, inc *core.Incident, event string, sub subject, s core.Settings, only map[string]bool) int {
	return e.announceAs(ctx, inc, event, sub, s, only, core.Actor{}, "")
}

// announceAs queues a message about an incident, said by someone — the
// agent handing it over — with what they noted.
//
// When a message goes out depends on who reads the channel. An agent's
// channel hears at once: an agent does not sleep. A channel people read
// waits out quiet hours unless the news is critical, and — while the first
// responder owns the incident — waits for the responder too, so that what
// it deals with wakes nobody.
func (e *Engine) announceAs(ctx context.Context, inc *core.Incident, event string, sub subject, s core.Settings,
	only map[string]bool, by core.Actor, note string) int {
	if sub.Muted {
		return 0
	}
	channels, err := e.store.Channels(ctx)
	if err != nil {
		e.log.Error("could not load channels", "error", err)
		return 0
	}
	now := e.stamp()
	raw, err := json.Marshal(e.composeAs(*inc, event, s, by, note))
	if err != nil {
		e.log.Error("could not encode a message", "error", err)
		return 0
	}

	// Quiet hours hold back everything except what cannot wait: a critical
	// problem, and a date reminder — whose hour the user picked themselves.
	var quietUntil time.Time
	urgent := inc.Severity == core.Critical && event != core.EventResolved
	if !urgent && inc.Kind != core.IncidentDue {
		quietUntil = s.Quiet.QuietUntil(e.now().In(s.Location())).UTC()
	}
	// The responder's hold: news of an operational incident it owns waits
	// for it. Critical news never waits for anyone, and nor does a message
	// meant for some channels in particular.
	var heldFor string
	var holdUntil time.Time
	if only == nil && !urgent && (event == core.EventOpened || event == core.EventEscalated) && core.RespondsTo(inc.Kind) &&
		inc.Assignee != nil && inc.Assignee.IsAgent() && inc.Assignee.ID == s.Responder.Agent {
		heldFor, holdUntil = inc.Assignee.ID, now.Add(s.Responder.Hold())
	}

	topic := core.TopicOf(inc.Kind)
	queued := 0
	for _, ch := range channels {
		if ch.ID == sub.SkipChannel || !ch.Enabled {
			continue
		}
		if only != nil {
			if !only[ch.ID] {
				continue
			}
		} else if !ch.Wants(topic, inc.Severity) {
			continue
		}
		// A hand-over is for the person; an agent told it is doing its own
		// job has nothing to wake up for.
		if event == core.EventHandoff && ch.ForAgent() {
			continue
		}
		d := core.Delivery{
			IncidentID: inc.ID, Event: event, ChannelID: ch.ID, Channel: ch.Name, Message: raw,
			Status: core.DeliveryPending, NotBefore: now, CreatedAt: now,
		}
		if !ch.ForAgent() {
			if !quietUntil.IsZero() {
				d.NotBefore = quietUntil
			}
			if heldFor != "" {
				d.HeldFor = heldFor
				if holdUntil.After(d.NotBefore) {
					d.NotBefore = holdUntil
				}
			}
		}
		if e.mute {
			d.Status, d.LastError = core.DeliveryDropped, mutedReason
		}
		if err := e.store.Enqueue(ctx, &d); err != nil {
			e.log.Error("could not queue a notification", "channel", ch.Name, "error", err)
			continue
		}
		queued++
	}
	if queued > 0 {
		inc.NotifiedAt = &now
		inc.NotifyCount++
		e.changed(ctx, ChangedActivity)
		e.wakeAfter(ctx)
	}
	return queued
}

// sameData compares two incident payloads the way they will be stored: as JSON.
func sameData(a, b map[string]any) bool {
	return reflect.DeepEqual(toMap(a), toMap(b))
}

// closeSubject resolves everything open on a subject that is going away,
// without announcing it: deleting an account is not a recovery.
func (e *Engine) closeSubject(ctx context.Context, subjectType, subjectID string) error {
	open, err := e.store.OpenIncidentsOf(ctx, subjectType, subjectID)
	if err != nil {
		return err
	}
	now := e.now().UTC().Truncate(time.Second)
	for _, inc := range open {
		inc.State, inc.ResolvedAt, inc.UpdatedAt = core.StateResolved, &now, now
		if _, err := e.store.DropPendingFor(ctx, inc.ID, "the subject was removed"); err != nil {
			return err
		}
		if err := e.store.SaveIncident(ctx, inc); err != nil {
			return err
		}
		resolved := incidentEvent(core.EventIncidentResolved, core.System, inc)
		resolved.Data["removed"] = true
		e.record(ctx, resolved)
	}
	return nil
}
