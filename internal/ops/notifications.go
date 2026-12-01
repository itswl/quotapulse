package ops

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/itswl/quotapulse/internal/core"
	"github.com/itswl/quotapulse/internal/engine"
	"github.com/itswl/quotapulse/internal/notify"
	"github.com/itswl/quotapulse/internal/store"
)

// Notifications: the log of what was sent and what was not — which is where
// to look when someone expected a message — and, with admin, the channels
// things are sent through.

var deliveryStatuses = []string{core.DeliveryPending, core.DeliverySent, core.DeliveryFailed, core.DeliveryDropped}

// delivery is one message bound for one channel, without the message
// itself.
type delivery struct {
	ID         int64      `json:"id"`
	IncidentID string     `json:"incident_id"`
	Event      string     `json:"event" jsonschema:"opened, escalated, reminder, resolved, digest or test"`
	ChannelID  string     `json:"channel_id"`
	Channel    string     `json:"channel" jsonschema:"the channel's name when the message was queued"`
	Status     string     `json:"status" jsonschema:"pending, sent, failed (gave up after retrying) or dropped (deliberately not sent: muted, or the channel is gone)"`
	Attempts   int        `json:"attempts"`
	NotBefore  time.Time  `json:"not_before" jsonschema:"when the next attempt is due, while it is pending"`
	LastError  string     `json:"last_error,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
	SentAt     *time.Time `json:"sent_at,omitempty"`
}

func deliveryOf(d core.Delivery) delivery {
	return delivery{
		ID: d.ID, IncidentID: d.IncidentID, Event: d.Event, ChannelID: d.ChannelID, Channel: d.Channel,
		Status: d.Status, Attempts: d.Attempts, NotBefore: d.NotBefore, LastError: d.LastError,
		CreatedAt: d.CreatedAt, SentAt: d.SentAt,
	}
}

type listDeliveriesIn struct {
	Incident string `json:"incident,omitempty" jsonschema:"only the messages about this incident, by id"`
	Channel  string `json:"channel,omitempty" jsonschema:"only the messages sent to this channel, by id or name"`
	Status   string `json:"status,omitempty" jsonschema:"only the messages with this status: pending, sent, failed or dropped"`
	Limit    int    `json:"limit,omitempty" jsonschema:"how many to return, 1-500 (default 100)"`
	Before   int64  `json:"before,omitempty" jsonschema:"page backwards: only the messages with a smaller id — the id of the last one you have"`
}

type listDeliveriesOut struct {
	Context
	Deliveries []delivery `json:"deliveries"`
}

func (o *Ops) listDeliveries(ctx context.Context, c *Call, in listDeliveriesIn) (listDeliveriesOut, error) {
	if in.Status != "" && !slices.Contains(deliveryStatuses, in.Status) {
		return listDeliveriesOut{}, &engine.InvalidError{Reason: "status must be pending, sent, failed or dropped"}
	}
	if in.Limit < 0 || in.Limit > 500 {
		return listDeliveriesOut{}, &engine.InvalidError{Reason: "limit must be between 1 and 500"}
	}
	limit := in.Limit
	if limit == 0 {
		limit = 100
	}
	// The log has no status filter of its own, so a status is picked out
	// after reading: read the most the log will give, then stop at the limit.
	filter := store.DeliveryFilter{IncidentID: strings.TrimSpace(in.Incident), Limit: limit, BeforeID: in.Before}
	if in.Status != "" {
		filter.Limit = 500
	}
	if ref := strings.TrimSpace(in.Channel); ref != "" {
		channel, err := o.findChannel(ctx, c, ref)
		if err != nil {
			return listDeliveriesOut{}, err
		}
		filter.ChannelID = channel.ID
	}
	rows, err := o.e.Deliveries(ctx, filter)
	if err != nil {
		return listDeliveriesOut{}, err
	}
	settings, err := o.e.Settings(ctx)
	if err != nil {
		return listDeliveriesOut{}, err
	}
	out := listDeliveriesOut{Context: o.contextOf(c, settings), Deliveries: []delivery{}}
	for _, d := range rows {
		if (in.Status == "" || d.Status == in.Status) && len(out.Deliveries) < limit {
			out.Deliveries = append(out.Deliveries, deliveryOf(d))
		}
	}
	return out, nil
}

// ---------- admin ----------

// noIn is the input of a tool that takes nothing.
type noIn struct{}

type sendDigestOut struct {
	Queued bool `json:"queued" jsonschema:"true: the digest is on its way now, in the background"`
}

func (o *Ops) sendDigest(ctx context.Context, c *Call, _ noIn) (sendDigestOut, error) {
	c.About(core.SubjectSystem, "", "digest")
	if err := o.e.SendDigest(ctx); err != nil {
		return sendDigestOut{}, err
	}
	return sendDigestOut{Queued: true}, nil
}

type retryDeliveryIn struct {
	Delivery int64 `json:"delivery" jsonschema:"the id of a failed delivery, from list_deliveries"`
}

type deliveryOut struct {
	Context
	Delivery delivery `json:"delivery"`
}

func (o *Ops) retryDelivery(ctx context.Context, c *Call, in retryDeliveryIn) (deliveryOut, error) {
	if in.Delivery <= 0 {
		return deliveryOut{}, &engine.InvalidError{Reason: "delivery is required: the id of a delivery from list_deliveries"}
	}
	d, err := o.e.RetryDelivery(ctx, in.Delivery)
	if err != nil {
		return deliveryOut{}, err
	}
	c.About(core.SubjectChannel, d.ChannelID, d.Channel)
	c.Note("delivery", d.ID)
	settings, err := o.e.Settings(ctx)
	if err != nil {
		return deliveryOut{}, err
	}
	return deliveryOut{Context: o.contextOf(c, settings), Delivery: deliveryOf(d)}, nil
}

type listChannelTypesOut struct {
	Types []notify.Type `json:"types" jsonschema:"each kind of channel, with the settings — the fields — it needs"`
}

func (o *Ops) listChannelTypes(_ context.Context, c *Call, _ noIn) (listChannelTypesOut, error) {
	return listChannelTypesOut{Types: notify.Types()}, nil
}

type listChannelsOut struct {
	Context
	Channels []engine.ChannelView `json:"channels" jsonschema:"each channel with its settings, secrets masked, and how its recent deliveries went"`
}

func (o *Ops) listChannels(ctx context.Context, c *Call, _ noIn) (listChannelsOut, error) {
	channels, err := o.e.Channels(ctx, c.Lang)
	if err != nil {
		return listChannelsOut{}, err
	}
	settings, err := o.e.Settings(ctx)
	if err != nil {
		return listChannelsOut{}, err
	}
	return listChannelsOut{Context: o.contextOf(c, settings), Channels: channels}, nil
}

// findChannel resolves an id, or a name that matches exactly one channel.
func (o *Ops) lookupChannel(ctx context.Context, c *Call, ref string) (engine.ChannelView, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return engine.ChannelView{}, &engine.InvalidError{Reason: "channel is required: an id or a name from list_channels"}
	}
	channels, err := o.e.Channels(ctx, c.Lang)
	if err != nil {
		return engine.ChannelView{}, err
	}
	var matches []engine.ChannelView
	for _, c := range channels {
		if c.ID == ref {
			return c, nil
		}
		if strings.EqualFold(c.Name, ref) {
			matches = append(matches, c)
		}
	}
	switch len(matches) {
	case 1:
		return matches[0], nil
	case 0:
		return engine.ChannelView{}, notFound("channel", ref, "see list_channels")
	}
	err = &Error{Code: CodeAmbiguous, Status: 409, Message: fmt.Sprintf("%d channels match %q", len(matches), ref), Hint: "use the id"}
	for _, c := range matches {
		err.(*Error).Matches = append(err.(*Error).Matches, Match{ID: c.ID, Name: c.Name})
	}
	return engine.ChannelView{}, err
}

type channelRefIn struct {
	Channel string `json:"channel" jsonschema:"the channel's id, or its name as shown in list_channels"`
}

type channelOut struct {
	Context
	Channel engine.ChannelView `json:"channel"`
}

func (o *Ops) channelResult(ctx context.Context, c *Call, view engine.ChannelView) (channelOut, error) {
	settings, err := o.e.Settings(ctx)
	if err != nil {
		return channelOut{}, err
	}
	return channelOut{Context: o.contextOf(c, settings), Channel: view}, nil
}

type addChannelIn struct {
	Name        string            `json:"name"`
	Type        string            `json:"type" jsonschema:"a channel type's id, from list_channel_types"`
	Config      map[string]string `json:"config,omitempty" jsonschema:"the type's settings by key, as list_channel_types describes them"`
	Topics      []string          `json:"topics,omitempty" jsonschema:"what it hears about: meters, dates, system, digest; everything when omitted"`
	MinSeverity string            `json:"min_severity,omitempty" jsonschema:"the least severe incident it wants: info, warning or critical; info when omitted"`
	Enabled     *bool             `json:"enabled,omitempty"`
	Agent       string            `json:"agent,omitempty" jsonschema:"make it an agent's channel — how that agent is woken — by the agent's name or id; people read it when omitted"`
}

func (o *Ops) addChannel(ctx context.Context, c *Call, in addChannelIn) (channelOut, error) {
	input := engine.ChannelInput{Name: &in.Name, Type: &in.Type, Config: in.Config, Enabled: in.Enabled}
	if in.Agent != "" {
		a, err := o.findAgent(ctx, c, in.Agent)
		if err != nil {
			return channelOut{}, err
		}
		input.AgentID = &a.ID
	}
	if in.Topics != nil {
		input.Topics = &in.Topics
	}
	if in.MinSeverity != "" {
		input.MinSeverity = &in.MinSeverity
	}
	view, err := o.e.CreateChannel(ctx, input, c.Lang)
	if err != nil {
		return channelOut{}, err
	}
	c.About(core.SubjectChannel, view.ID, view.Name)
	return o.channelResult(ctx, c, view)
}

// updateChannelIn edits a channel. A field left out keeps its value. A
// channel's type cannot be changed.
type updateChannelIn struct {
	Channel     string            `json:"channel" jsonschema:"the channel's id, or its name as shown in list_channels"`
	Name        *string           `json:"name,omitempty"`
	Config      map[string]string `json:"config,omitempty" jsonschema:"the settings to change, by key; a secret left out keeps its stored value"`
	Topics      *[]string         `json:"topics,omitempty" jsonschema:"what it hears about: meters, dates, system, digest"`
	MinSeverity *string           `json:"min_severity,omitempty" jsonschema:"the least severe incident it wants: info, warning or critical"`
	Enabled     *bool             `json:"enabled,omitempty"`
	Agent       *string           `json:"agent,omitempty" jsonschema:"the agent it wakes, by name or id; empty makes it a channel people read"`
}

func (o *Ops) updateChannel(ctx context.Context, c *Call, in updateChannelIn) (channelOut, error) {
	view, err := o.findChannel(ctx, c, in.Channel)
	if err != nil {
		return channelOut{}, err
	}
	input := engine.ChannelInput{Name: in.Name, Config: in.Config, Topics: in.Topics, MinSeverity: in.MinSeverity, Enabled: in.Enabled}
	if in.Agent != nil {
		id := ""
		if strings.TrimSpace(*in.Agent) != "" {
			a, err := o.findAgent(ctx, c, *in.Agent)
			if err != nil {
				return channelOut{}, err
			}
			id = a.ID
		}
		input.AgentID = &id
	}
	updated, err := o.e.UpdateChannel(ctx, view.ID, input, c.Lang)
	if err != nil {
		return channelOut{}, err
	}
	return o.channelResult(ctx, c, updated)
}

func (o *Ops) deleteChannel(ctx context.Context, c *Call, in channelRefIn) (deletedOut, error) {
	view, err := o.findChannel(ctx, c, in.Channel)
	if err != nil {
		return deletedOut{}, err
	}
	if err := o.e.DeleteChannel(ctx, view.ID); err != nil {
		return deletedOut{}, err
	}
	return deletedOut{Deleted: true}, nil
}

type testChannelOut struct {
	OK    bool   `json:"ok" jsonschema:"false when the platform refused the test message"`
	Error string `json:"error,omitempty"`
}

// testChannel sends a test message. A refusal by the platform is the
// answer, not a failure of the tool.
func (o *Ops) testChannel(ctx context.Context, c *Call, in channelRefIn) (testChannelOut, error) {
	view, err := o.findChannel(ctx, c, in.Channel)
	if err != nil {
		return testChannelOut{}, err
	}
	switch err := o.e.TestChannel(ctx, view.ID); {
	case err == nil:
		return testChannelOut{OK: true}, nil
	case engine.IsInvalid(err):
		return testChannelOut{OK: false, Error: err.Error()}, nil
	default:
		return testChannelOut{}, err
	}
}

// findChannel resolves an id, or a name that matches exactly one channel, and makes it
// what the call is about.
func (o *Ops) findChannel(ctx context.Context, c *Call, ref string) (engine.ChannelView, error) {
	v, err := o.lookupChannel(ctx, c, ref)
	if err == nil {
		c.About(core.SubjectChannel, v.ID, v.Name)
	}
	return v, err
}
