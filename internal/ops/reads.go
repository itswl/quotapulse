// The read-only tools that are neither meters (meters.go) nor the admin
// side (settings.go): the overview, dates, a month's spend and the incident
// history.
package ops

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/itswl/quotapulse/internal/core"
	"github.com/itswl/quotapulse/internal/engine"
	"github.com/itswl/quotapulse/internal/i18n"
	"github.com/itswl/quotapulse/internal/recur"
	"github.com/itswl/quotapulse/internal/store"
)

type attentionIn struct {
	Days int `json:"days,omitempty" jsonschema:"how many days ahead to look for dates, 1-366; the user's setting when omitted"`
}

// counts says how much is configured.
type counts struct {
	Accounts int `json:"accounts"`
	Meters   int `json:"meters"`
	Dates    int `json:"dates"`
	Channels int `json:"channels"`
}

type attentionOut struct {
	Context
	Status             string     `json:"status" jsonschema:"ok, warning or critical: the worst thing that is open"`
	Summary            string     `json:"summary" jsonschema:"the situation in one sentence"`
	Open               []Incident `json:"open"`
	Upcoming           []Date     `json:"upcoming"`
	NotificationsMuted bool       `json:"notifications_muted" jsonschema:"true while notifications are recorded but not sent"`
	Counts             counts     `json:"counts" jsonschema:"how much is configured"`
}

func (o *Ops) attention(ctx context.Context, c *Call, in attentionIn) (attentionOut, error) {
	if in.Days < 0 || in.Days > 366 {
		return attentionOut{}, &engine.InvalidError{Reason: "days must be between 1 and 366"}
	}
	overview, err := o.e.Overview(ctx, c.Lang)
	if err != nil {
		return attentionOut{}, err
	}
	out := attentionOut{
		Context: Context{Now: overview.Now, Timezone: overview.Timezone}, Status: overview.Status,
		Open: []Incident{}, Upcoming: []Date{}, NotificationsMuted: overview.Muted,
		Counts: counts{Accounts: overview.Counts.Accounts, Meters: overview.Counts.Meters, Dates: overview.Counts.Reminders, Channels: overview.Counts.Channels},
	}
	for _, inc := range overview.Attention {
		// A date that is merely near is "upcoming", not a problem.
		if inc.Kind == core.IncidentDue {
			continue
		}
		out.Open = append(out.Open, incidentOf(inc))
	}
	dates := overview.Upcoming
	if in.Days > 0 {
		if dates, err = o.datesWithin(ctx, c, in.Days); err != nil {
			return out, err
		}
	}
	for _, d := range dates {
		out.Upcoming = append(out.Upcoming, o.dateOf(c, d))
	}
	l := i18n.Of(c.Lang)
	switch {
	case len(out.Open) == 0 && len(out.Upcoming) == 0:
		out.Summary = l.Pick("Nothing needs attention.", "没有需要关注的事。")
	case len(out.Open) == 0:
		out.Summary = fmt.Sprintf(l.Pick("Nothing is wrong. Next date: %s, %s.", "一切正常。下一个日期：%s，%s。"),
			out.Upcoming[0].Title, l.Until(*out.Upcoming[0].Days))
	default:
		out.Summary = fmt.Sprintf(l.Pick("%d open: %s", "%d 个未处理：%s"), len(out.Open), out.Open[0].Headline)
		if len(out.Open) > 1 {
			out.Summary += fmt.Sprintf(l.Pick(" (and %d more)", "（还有 %d 个）"), len(out.Open)-1)
		}
		out.Summary += l.Pick(".", "。")
	}
	return out, nil
}

func (o *Ops) datesWithin(ctx context.Context, c *Call, days int) ([]engine.ReminderView, error) {
	all, err := o.e.Reminders(ctx, c.Lang)
	if err != nil {
		return nil, err
	}
	var out []engine.ReminderView
	for _, r := range all {
		if r.Days != nil && *r.Days <= days && r.State != "disabled" {
			out = append(out, r)
		}
	}
	return out, nil
}

type listDatesIn struct {
	Days  int    `json:"days,omitempty" jsonschema:"only dates within this many days, 1-3660 (default 90)"`
	Query string `json:"query,omitempty" jsonschema:"only dates whose title contains this text"`
	// IncludeInactive lists every date, and ignores days: also the ones
	// that are disabled, snoozed, or have nothing ahead.
	IncludeInactive bool `json:"include_inactive,omitempty" jsonschema:"list every date, whatever its state, and ignore days: also the disabled ones and those with nothing ahead"`
}

type listDatesOut struct {
	Context
	Today string `json:"today" jsonschema:"today's date in the user's time zone"`
	Dates []Date `json:"dates"`
}

func (o *Ops) listDates(ctx context.Context, c *Call, in listDatesIn) (listDatesOut, error) {
	if in.Days < 0 || in.Days > 3660 {
		return listDatesOut{}, &engine.InvalidError{Reason: "days must be between 1 and 3660"}
	}
	days := in.Days
	if days == 0 {
		days = 90
	}
	settings, err := o.e.Settings(ctx)
	if err != nil {
		return listDatesOut{}, err
	}
	var views []engine.ReminderView
	if in.IncludeInactive {
		if views, err = o.e.Reminders(ctx, c.Lang); err != nil {
			return listDatesOut{}, err
		}
	} else if views, err = o.datesWithin(ctx, c, days); err != nil {
		return listDatesOut{}, err
	}
	now := o.e.Now()
	out := listDatesOut{
		Context: Context{Now: now.UTC(), Timezone: settings.Timezone},
		Today:   recur.DateOf(now.In(settings.Location())).String(), Dates: []Date{},
	}
	query := strings.ToLower(strings.TrimSpace(in.Query))
	for _, v := range views {
		if query == "" || strings.Contains(strings.ToLower(v.Title), query) {
			out.Dates = append(out.Dates, o.dateOf(c, v))
		}
	}
	return out, nil
}

type getSpendIn struct {
	Month string `json:"month,omitempty" jsonschema:"a calendar month as YYYY-MM; the current month when omitted"`
}

type spendRow struct {
	Meter     string   `json:"meter"`
	Unit      string   `json:"unit"`
	Spend     float64  `json:"spend" jsonschema:"in the meter's own unit"`
	Projected float64  `json:"projected" jsonschema:"where the month ends up at the expected burn"`
	Budget    *float64 `json:"budget,omitempty"`
	Base      *float64 `json:"spend_in_base,omitempty" jsonschema:"the spend in the base currency; absent when the unit is not a currency or has no rate"`
}

type renewalRow struct {
	Title    string   `json:"title"`
	Date     string   `json:"date"`
	Amount   float64  `json:"amount"`
	Currency string   `json:"currency"`
	Base     *float64 `json:"amount_in_base,omitempty"`
}

// spendDay is one day's metered total, in the base currency.
type spendDay struct {
	Date   string  `json:"date"`
	Amount float64 `json:"amount"`
}

// spendMonth is a past month's total.
type spendMonth struct {
	Month string  `json:"month"`
	Total float64 `json:"total" jsonschema:"metered spend, in the base currency"`
	Fixed float64 `json:"fixed" jsonschema:"the renewals that fell in that month"`
}

type getSpendOut struct {
	Context
	Month       string       `json:"month"`
	Base        string       `json:"base_currency"`
	IsCurrent   bool         `json:"is_current" jsonschema:"whether this is the month in progress"`
	Total       float64      `json:"total" jsonschema:"metered spend so far, in the base currency"`
	Projected   float64      `json:"projected" jsonschema:"metered spend expected by the end of the month"`
	Renewals    float64      `json:"renewals_total" jsonschema:"sum of the dated renewals that fall in the month, in the base currency"`
	DaysElapsed float64      `json:"days_elapsed,omitempty" jsonschema:"how far into the month, in days; only for the month in progress"`
	DaysInMonth int          `json:"days_in_month,omitempty"`
	Rows        []spendRow   `json:"meters"`
	RenewalRows []renewalRow `json:"renewals"`
	Daily       []spendDay   `json:"daily" jsonschema:"each day's metered total so far, in the base currency"`
	History     []spendMonth `json:"history" jsonschema:"the months before, newest last"`
	Unconverted []string     `json:"unconverted" jsonschema:"currencies with no exchange rate, which are therefore not in the totals"`
}

func (o *Ops) getSpend(ctx context.Context, c *Call, in getSpendIn) (getSpendOut, error) {
	spend, err := o.e.Spend(ctx, strings.TrimSpace(in.Month), c.Lang)
	if err != nil {
		return getSpendOut{}, err
	}
	settings, err := o.e.Settings(ctx)
	if err != nil {
		return getSpendOut{}, err
	}
	out := getSpendOut{
		Context: Context{Now: o.e.Now().UTC(), Timezone: settings.Timezone},
		Month:   spend.Month, Base: spend.Base, IsCurrent: spend.IsCurrent,
		Total: round2(spend.Total), Projected: round2(spend.Projected),
		Renewals: round2(spend.Fixed), Rows: []spendRow{}, RenewalRows: []renewalRow{}, Unconverted: spend.Unconverted,
		Daily: []spendDay{}, History: []spendMonth{},
	}
	if spend.IsCurrent {
		out.DaysElapsed, out.DaysInMonth = spend.DaysElapsed, spend.DaysInMonth
	}
	for _, row := range spend.Rows {
		out.Rows = append(out.Rows, spendRow{
			Meter: row.Display, Unit: row.Unit, Spend: round2(row.Spend), Projected: round2(row.Projected),
			Budget: row.Budget, Base: rounded(row.Base),
		})
	}
	for _, r := range spend.Renewals {
		out.RenewalRows = append(out.RenewalRows, renewalRow{
			Title: r.Title, Date: r.Date.String(), Amount: r.Amount, Currency: r.Currency, Base: rounded(r.Base),
		})
	}
	for _, d := range spend.Daily {
		out.Daily = append(out.Daily, spendDay{Date: d.Date.String(), Amount: round2(d.Amount)})
	}
	for _, m := range spend.History {
		out.History = append(out.History, spendMonth{Month: m.Month, Total: round2(m.Total), Fixed: round2(m.Fixed)})
	}
	return out, nil
}

type listIncidentsIn struct {
	State       string `json:"state,omitempty" jsonschema:"open or resolved; both when omitted"`
	SubjectType string `json:"subject_type,omitempty" jsonschema:"only incidents about this kind of thing: meter, account, reminder or channel"`
	SubjectID   string `json:"subject_id,omitempty" jsonschema:"only incidents about this one thing, by id"`
	Limit       int    `json:"limit,omitempty" jsonschema:"how many to return, 1-500 (default 20)"`
	Before      string `json:"before,omitempty" jsonschema:"page backwards: only incidents opened before this moment, RFC 3339 — the opened_at of the last one you have"`
}

type listIncidentsOut struct {
	Context
	Incidents []Incident `json:"incidents"`
}

func (o *Ops) listIncidents(ctx context.Context, c *Call, in listIncidentsIn) (listIncidentsOut, error) {
	if in.State != "" && in.State != core.StateOpen && in.State != core.StateResolved {
		return listIncidentsOut{}, &engine.InvalidError{Reason: "state must be open or resolved"}
	}
	switch in.SubjectType {
	case "", core.SubjectMeter, core.SubjectAccount, core.SubjectReminder, core.SubjectChannel:
	default:
		return listIncidentsOut{}, &engine.InvalidError{Reason: "subject_type must be meter, account, reminder or channel"}
	}
	if in.Limit < 0 || in.Limit > 500 {
		return listIncidentsOut{}, &engine.InvalidError{Reason: "limit must be between 1 and 500"}
	}
	limit := in.Limit
	if limit == 0 {
		limit = 20
	}
	filter := store.IncidentFilter{State: in.State, SubjectType: in.SubjectType, SubjectID: strings.TrimSpace(in.SubjectID), Limit: limit}
	if in.Before != "" {
		before, err := time.Parse(time.RFC3339, in.Before)
		if err != nil {
			return listIncidentsOut{}, &engine.InvalidError{Reason: "before must be an RFC 3339 time"}
		}
		filter.Before = before
	}
	settings, err := o.e.Settings(ctx)
	if err != nil {
		return listIncidentsOut{}, err
	}
	views, err := o.e.Incidents(ctx, filter, c.Lang)
	if err != nil {
		return listIncidentsOut{}, err
	}
	out := listIncidentsOut{Context: o.contextOf(c, settings), Incidents: []Incident{}}
	for _, v := range views {
		out.Incidents = append(out.Incidents, incidentOf(v))
	}
	return out, nil
}
