package ops

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/itswl/quotapulse/internal/core"
	"github.com/itswl/quotapulse/internal/engine"
	"github.com/itswl/quotapulse/internal/i18n"
)

// Meters: reading them, and — with the right scope — silencing one, changing
// its rules or removing it.

// ---------- read tools ----------

type listMetersIn struct {
	Query string `json:"query,omitempty" jsonschema:"only meters whose name, account or provider contains this text"`
	Kind  string `json:"kind,omitempty" jsonschema:"only this kind: balance, quota or counter"`
}

type listMetersOut struct {
	Context
	Meters []Meter `json:"meters"`
}

func (o *Ops) listMeters(ctx context.Context, c *Call, in listMetersIn) (listMetersOut, error) {
	if in.Kind != "" && !core.Kind(in.Kind).Valid() {
		return listMetersOut{}, &engine.InvalidError{Reason: "kind must be balance, quota or counter"}
	}
	views, settings, err := o.meters(ctx, c)
	if err != nil {
		return listMetersOut{}, err
	}
	now := o.e.Now()
	out := listMetersOut{Context: Context{Now: now.UTC(), Timezone: settings.Timezone}, Meters: []Meter{}}
	query := strings.ToLower(strings.TrimSpace(in.Query))
	for _, v := range views {
		if v.Hidden || (in.Kind != "" && string(v.Kind) != in.Kind) {
			continue
		}
		m := meterOf(v, i18n.Of(c.Lang), now)
		if query != "" && !strings.Contains(strings.ToLower(m.Name+" "+m.Account+" "+m.Provider), query) {
			continue
		}
		out.Meters = append(out.Meters, m)
	}
	return out, nil
}

func (o *Ops) meters(ctx context.Context, c *Call) ([]engine.MeterView, core.Settings, error) {
	settings, err := o.e.Settings(ctx)
	if err != nil {
		return nil, settings, err
	}
	views, err := o.e.Meters(ctx, c.Lang)
	return views, settings, err
}

// findMeter resolves an id, or a name that matches exactly one meter.
func (o *Ops) lookupMeter(ctx context.Context, c *Call, ref string) (engine.MeterView, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return engine.MeterView{}, &engine.InvalidError{Reason: "meter is required: an id or a name from list_meters"}
	}
	views, _, err := o.meters(ctx, c)
	if err != nil {
		return engine.MeterView{}, err
	}
	var matches []engine.MeterView
	for _, v := range views {
		if v.ID == ref {
			return v, nil
		}
		if strings.EqualFold(v.Display, ref) || strings.EqualFold(v.Name, ref) || strings.EqualFold(v.Key, ref) {
			matches = append(matches, v)
		}
	}
	switch len(matches) {
	case 1:
		return matches[0], nil
	case 0:
		return engine.MeterView{}, notFound("meter", ref, "see list_meters")
	}
	err = &Error{Code: CodeAmbiguous, Status: 409, Message: fmt.Sprintf("%d meters match %q", len(matches), ref), Hint: "use the id"}
	for _, v := range matches {
		err.(*Error).Matches = append(err.(*Error).Matches, Match{ID: v.ID, Name: v.Display})
	}
	return engine.MeterView{}, err
}

// seriesRanges is how far back a meter's history can be read.
var seriesRanges = map[string]bool{"24h": true, "7d": true, "30d": true, "90d": true, "1y": true}

type getMeterIn struct {
	Meter string `json:"meter" jsonschema:"the meter's id, or its name as shown in list_meters"`
	Range string `json:"range,omitempty" jsonschema:"how far back to read: 24h, 7d, 30d (the default), 90d or 1y"`
	Days  int    `json:"days,omitempty" jsonschema:"how many days of daily spend to include, 1-366 (default 14; the whole range when range is given)"`
}

type dailySpend struct {
	Date  string  `json:"date"`
	Spend float64 `json:"spend"`
	TopUp float64 `json:"top_up,omitempty"`
}

type getMeterOut struct {
	Context
	Meter     Meter        `json:"meter"`
	Rules     core.Rules   `json:"rules" jsonschema:"the conditions that open an incident for this meter; absent ones use the defaults"`
	Incidents []Incident   `json:"incidents" jsonschema:"what is open on this meter"`
	Daily     []dailySpend `json:"daily" jsonschema:"spend per day in the user's time zone, oldest first; empty for a quota"`
	TopUps    []topUp      `json:"top_ups" jsonschema:"recent top-ups, oldest first; empty for a quota"`
}

func (o *Ops) getMeter(ctx context.Context, c *Call, in getMeterIn) (getMeterOut, error) {
	view, err := o.findMeter(ctx, c, in.Meter)
	if err != nil {
		return getMeterOut{}, err
	}
	return o.meterDetail(ctx, c, view, in)
}

// meterDetail is what get_meter and update_meter answer with.
func (o *Ops) meterDetail(ctx context.Context, c *Call, view engine.MeterView, in getMeterIn) (getMeterOut, error) {
	if in.Days < 0 || in.Days > 366 {
		return getMeterOut{}, &engine.InvalidError{Reason: "days must be between 1 and 366"}
	}
	rangeName := strings.TrimSpace(in.Range)
	switch {
	case rangeName == "":
		rangeName = "30d"
		if in.Days > 30 {
			rangeName = "90d"
		}
	case !seriesRanges[rangeName]:
		return getMeterOut{}, &engine.InvalidError{Reason: "range must be one of 24h, 7d, 30d, 90d, 1y"}
	}
	settings, err := o.e.Settings(ctx)
	if err != nil {
		return getMeterOut{}, err
	}
	now := o.e.Now()
	out := getMeterOut{
		Context: Context{Now: now.UTC(), Timezone: settings.Timezone},
		Meter:   meterOf(view, i18n.Of(c.Lang), now), Rules: view.Rules, Incidents: []Incident{}, Daily: []dailySpend{}, TopUps: []topUp{},
	}
	for _, inc := range view.Incidents {
		out.Incidents = append(out.Incidents, incidentOf(inc))
	}
	if view.Kind == core.Quota {
		return out, nil
	}
	series, err := o.e.Series(ctx, view.ID, rangeName, c.Lang)
	if err != nil {
		return out, err
	}
	days := in.Days
	if days == 0 {
		days = 14
		if in.Range != "" {
			days = 366
		}
	}
	daily := series.Daily
	if len(daily) > days {
		daily = daily[len(daily)-days:]
	}
	for _, d := range daily {
		out.Daily = append(out.Daily, dailySpend{Date: d.Date.String(), Spend: round2(d.Spend), TopUp: round2(d.TopUp)})
	}
	for _, ev := range series.TopUps {
		out.TopUps = append(out.TopUps, topUp{At: ev.At.UTC(), Amount: round2(ev.Amount)})
	}
	return out, nil
}

// ---------- tools that change something ----------

type meterRefIn struct {
	Meter string `json:"meter" jsonschema:"the meter's id, or its name as shown in list_meters"`
}

type muteMeterIn struct {
	Meter string `json:"meter" jsonschema:"the meter's id, or its name as shown in list_meters"`
	Until string `json:"until" jsonschema:"hold notifications back until this moment, RFC 3339; it must be in the future"`
}

type meterOut struct {
	Context
	Meter Meter `json:"meter"`
}

func (o *Ops) muteMeter(ctx context.Context, c *Call, in muteMeterIn) (meterOut, error) {
	view, err := o.findMeter(ctx, c, in.Meter)
	if err != nil {
		return meterOut{}, err
	}
	until, err := time.Parse(time.RFC3339, strings.TrimSpace(in.Until))
	if err != nil {
		return meterOut{}, &engine.InvalidError{Reason: "until must be an RFC 3339 time in the future"}
	}
	view, err = o.e.MuteMeter(ctx, view.ID, &until, c.Lang)
	if err != nil {
		return meterOut{}, err
	}
	return o.meterResult(ctx, c, view)
}

func (o *Ops) unmuteMeter(ctx context.Context, c *Call, in meterRefIn) (meterOut, error) {
	view, err := o.findMeter(ctx, c, in.Meter)
	if err != nil {
		return meterOut{}, err
	}
	view, err = o.e.MuteMeter(ctx, view.ID, nil, c.Lang)
	if err != nil {
		return meterOut{}, err
	}
	return o.meterResult(ctx, c, view)
}

func (o *Ops) meterResult(ctx context.Context, c *Call, view engine.MeterView) (meterOut, error) {
	settings, err := o.e.Settings(ctx)
	if err != nil {
		return meterOut{}, err
	}
	return meterOut{Context: o.contextOf(c, settings), Meter: meterOf(view, i18n.Of(c.Lang), o.e.Now())}, nil
}

// ---------- admin ----------

// rulesIn is a meter's rules as an agent sends them. The stored rules mark
// nothing optional; here every rule is, so one can be sent alone — although
// rules always replace the old ones as a whole, and a rule left out goes
// back to the default.
type rulesIn struct {
	Low        *float64 `json:"low,omitempty" jsonschema:"the value at or below which an incident opens; for a balance or a quota"`
	RunwayDays *float64 `json:"runway_days,omitempty" jsonschema:"how many days of runway open a warning; for a balance"`
	Anomaly    *bool    `json:"anomaly,omitempty" jsonschema:"whether a burst of spend opens an incident; for a balance"`
	Budget     *float64 `json:"budget,omitempty" jsonschema:"a monthly ceiling on spend, in the meter's unit; 0 turns it off"`
	Pace       bool     `json:"pace,omitempty" jsonschema:"whether a quota that will run out before it resets opens an incident"`
	StaleAfter *int64   `json:"stale_after_seconds,omitempty" jsonschema:"for a meter reported from outside: how long its silence opens an incident, in seconds"`
}

func (r rulesIn) rules() core.Rules {
	return core.Rules{Low: r.Low, RunwayDays: r.RunwayDays, Anomaly: r.Anomaly, Budget: r.Budget, Pace: r.Pace, StaleAfter: r.StaleAfter}
}

type updateMeterIn struct {
	Meter  string   `json:"meter" jsonschema:"the meter's id, or its name as shown in list_meters"`
	Name   *string  `json:"name,omitempty" jsonschema:"a name of the meter's own; it is shown under it from then on"`
	Hidden *bool    `json:"hidden,omitempty" jsonschema:"a hidden meter is not judged: nothing opens on it"`
	Sort   *int     `json:"sort,omitempty" jsonschema:"where it sorts among its account's meters"`
	Unit   *string  `json:"unit,omitempty" jsonschema:"a pushed meter's unit; a sampled one takes its unit from its provider"`
	Rules  *rulesIn `json:"rules,omitempty" jsonschema:"the meter's rules as a whole: a rule left out goes back to the default, and 0 turns one off"`
}

func (o *Ops) updateMeter(ctx context.Context, c *Call, in updateMeterIn) (getMeterOut, error) {
	view, err := o.findMeter(ctx, c, in.Meter)
	if err != nil {
		return getMeterOut{}, err
	}
	if in.Name == nil && in.Hidden == nil && in.Sort == nil && in.Unit == nil && in.Rules == nil {
		return getMeterOut{}, &engine.InvalidError{Reason: "nothing to change: give at least one field besides meter"}
	}
	input := engine.MeterInput{Name: in.Name, Hidden: in.Hidden, Sort: in.Sort, Unit: in.Unit}
	if in.Rules != nil {
		rules := in.Rules.rules()
		input.Rules = &rules
	}
	updated, err := o.e.UpdateMeter(ctx, view.ID, input, c.Lang)
	if err != nil {
		return getMeterOut{}, err
	}
	return o.meterDetail(ctx, c, updated, getMeterIn{})
}

func (o *Ops) deleteMeter(ctx context.Context, c *Call, in meterRefIn) (deletedOut, error) {
	view, err := o.findMeter(ctx, c, in.Meter)
	if err != nil {
		return deletedOut{}, err
	}
	if err := o.e.DeleteMeter(ctx, view.ID); err != nil {
		return deletedOut{}, err
	}
	return deletedOut{Deleted: true}, nil
}

// findMeter resolves an id, or a name that matches exactly one meter, and makes it
// what the call is about.
func (o *Ops) findMeter(ctx context.Context, c *Call, ref string) (engine.MeterView, error) {
	v, err := o.lookupMeter(ctx, c, ref)
	if err == nil {
		c.About(core.SubjectMeter, v.ID, v.Display)
	}
	return v, err
}
