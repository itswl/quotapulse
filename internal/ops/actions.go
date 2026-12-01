// The tools that change something beyond the files named for their subject
// (accounts.go, dates.go, meters.go, notifications.go): adding a date,
// marking one done, acknowledging an incident, asking for a fresh reading,
// and reporting readings from outside.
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
)

type addDateIn struct {
	Title    string   `json:"title" jsonschema:"what the date is, e.g. a person's name or a subscription"`
	Kind     string   `json:"kind,omitempty" jsonschema:"renewal, birthday, anniversary, holiday, expiry or custom (the default)"`
	Freq     string   `json:"freq" jsonschema:"once, weekly, monthly or yearly"`
	Calendar string   `json:"calendar,omitempty" jsonschema:"solar (the default) or lunar; lunar works with monthly and yearly"`
	Date     string   `json:"date,omitempty" jsonschema:"for once: the day, as YYYY-MM-DD. With interval above 1: the day to count from"`
	Weekday  int      `json:"weekday,omitempty" jsonschema:"for weekly: 1 is Monday, 7 is Sunday"`
	Month    int      `json:"month,omitempty" jsonschema:"for yearly: the month, 1-12 (a lunar month when calendar is lunar)"`
	Day      int      `json:"day,omitempty" jsonschema:"for monthly and yearly: the day of the month"`
	Interval int      `json:"interval,omitempty" jsonschema:"every N weeks, months or years; needs date to count from"`
	Since    int      `json:"since,omitempty" jsonschema:"the year it started — a birth year — so reminders can say which one it is"`
	LeadDays []int    `json:"lead_days,omitempty" jsonschema:"days before the date on which to remind; 0 is the day itself. Default [0]"`
	Amount   float64  `json:"amount,omitempty" jsonschema:"what a renewal costs"`
	Currency string   `json:"currency,omitempty" jsonschema:"three-letter code for amount; the base currency when omitted"`
	Notes    string   `json:"notes,omitempty"`
	_        struct{} `json:"-"`
}

func (o *Ops) addDate(ctx context.Context, c *Call, in addDateIn) (dateOut, error) {
	rule, err := ruleOf(in.Freq, in.Calendar, in.Date, in.Weekday, in.Month, in.Day, in.Interval, in.Since)
	if err != nil {
		return dateOut{}, err
	}
	input := engine.ReminderInput{Title: &in.Title, Rule: &rule}
	if in.Kind != "" {
		input.Kind = &in.Kind
	}
	if in.LeadDays != nil {
		input.LeadDays = &in.LeadDays
	}
	if in.Amount != 0 {
		input.Amount = &in.Amount
	}
	if in.Currency != "" {
		input.Currency = &in.Currency
	}
	if in.Notes != "" {
		input.Notes = &in.Notes
	}
	// An agent that retries, or forgot it already added one, should not
	// leave the person with two reminders for one birthday.
	existing, err := o.e.Reminders(ctx, c.Lang)
	if err != nil {
		return dateOut{}, err
	}
	for _, r := range existing {
		if strings.EqualFold(strings.TrimSpace(r.Title), strings.TrimSpace(in.Title)) && sameRule(r.Rule, rule) {
			return dateOut{}, &Error{Code: CodeConflict, Status: 409, Message: fmt.Sprintf("a date called %q with the same rule already exists", r.Title),
				Hint: "change that one with update_date (its id is " + r.ID + "), or give this one another title", Matches: []Match{{ID: r.ID, Name: r.Title}}}
		}
	}
	view, err := o.e.CreateReminder(ctx, input, c.Lang)
	if err != nil {
		return dateOut{}, err
	}
	c.About(core.SubjectReminder, view.ID, view.Title)
	return o.dateResult(ctx, c, view)
}

type completeDateIn struct {
	Date string `json:"date" jsonschema:"the date's id, or its title as shown in list_dates"`
}

func (o *Ops) completeDate(ctx context.Context, c *Call, in completeDateIn) (dateOut, error) {
	view, err := o.findDate(ctx, c, in.Date)
	if err != nil {
		return dateOut{}, err
	}
	done, err := o.e.CompleteReminder(ctx, view.ID, c.Lang)
	if err != nil {
		return dateOut{}, err
	}
	return o.dateResult(ctx, c, done)
}

type sampleNowIn struct {
	Account string `json:"account,omitempty" jsonschema:"an account's id or name; every account when omitted"`
}

type sampleNowOut struct {
	Requested string `json:"requested" jsonschema:"what will be read"`
}

func (o *Ops) sampleNow(ctx context.Context, c *Call, in sampleNowIn) (sampleNowOut, error) {
	ref := strings.TrimSpace(in.Account)
	if ref == "" {
		return sampleNowOut{Requested: "every account"}, o.e.RequestSample(ctx, "")
	}
	account, err := o.findAccount(ctx, c, ref)
	if err != nil {
		return sampleNowOut{}, err
	}
	return sampleNowOut{Requested: account.Name}, o.e.RequestSample(ctx, account.ID)
}

type recordReadingIn struct {
	Meter         string   `json:"meter" jsonschema:"a short key for the meter: lowercase letters, digits, dots, dashes, underscores"`
	Value         float64  `json:"value" jsonschema:"the current value"`
	Kind          string   `json:"kind,omitempty" jsonschema:"balance, quota or counter; required the first time a meter is reported"`
	Unit          string   `json:"unit,omitempty" jsonschema:"a currency code, % or a label"`
	Name          string   `json:"name,omitempty" jsonschema:"a display name for a new meter"`
	Limit         *float64 `json:"limit,omitempty" jsonschema:"the size of a quota"`
	ResetsAt      string   `json:"resets_at,omitempty" jsonschema:"when a quota resets, RFC 3339"`
	WindowSeconds *int64   `json:"window_seconds,omitempty" jsonschema:"how long a quota's window is, in seconds"`
	At            string   `json:"at,omitempty" jsonschema:"when the reading was taken, RFC 3339; now when omitted. It may be in the past, never in the future"`
}

type recordReadingOut struct {
	Meter Meter `json:"meter"`
}

// push turns one reported reading into what the engine takes.
func (in recordReadingIn) push() (engine.Push, error) {
	push := engine.Push{Meter: in.Meter, Name: in.Name, Kind: core.Kind(in.Kind), Unit: in.Unit, Value: &in.Value, Limit: in.Limit, Window: in.WindowSeconds}
	for _, field := range []struct {
		name string
		text string
		into **time.Time
	}{{"resets_at", in.ResetsAt, &push.ResetsAt}, {"at", in.At, &push.At}} {
		if field.text == "" {
			continue
		}
		at, err := time.Parse(time.RFC3339, field.text)
		if err != nil {
			return push, &engine.InvalidError{Reason: field.name + " must be an RFC 3339 time"}
		}
		*field.into = &at
	}
	return push, nil
}

func (o *Ops) recordReading(ctx context.Context, c *Call, in recordReadingIn) (recordReadingOut, error) {
	push, err := in.push()
	if err != nil {
		return recordReadingOut{}, err
	}
	meters, err := o.e.Ingest(ctx, []engine.Push{push})
	if err != nil {
		return recordReadingOut{}, err
	}
	view, err := o.e.MeterView(ctx, meters[0].ID, c.Lang)
	if err != nil {
		return recordReadingOut{}, err
	}
	return recordReadingOut{Meter: meterOf(view, i18n.Of(c.Lang), o.e.Now())}, nil
}

type recordReadingsIn struct {
	Readings []recordReadingIn `json:"readings" jsonschema:"the readings, each in the shape record_reading takes; at most 500"`
}

type recordReadingsOut struct {
	Context
	Accepted int     `json:"accepted" jsonschema:"how many readings were taken"`
	Meters   []Meter `json:"meters" jsonschema:"the meters they belong to, each once"`
}

func (o *Ops) recordReadings(ctx context.Context, c *Call, in recordReadingsIn) (recordReadingsOut, error) {
	if len(in.Readings) == 0 || len(in.Readings) > 500 {
		return recordReadingsOut{}, &engine.InvalidError{Reason: "give between 1 and 500 readings"}
	}
	pushes := make([]engine.Push, 0, len(in.Readings))
	for _, r := range in.Readings {
		push, err := r.push()
		if err != nil {
			return recordReadingsOut{}, err
		}
		pushes = append(pushes, push)
	}
	meters, err := o.e.Ingest(ctx, pushes)
	if err != nil {
		return recordReadingsOut{}, err
	}
	settings, err := o.e.Settings(ctx)
	if err != nil {
		return recordReadingsOut{}, err
	}
	now := o.e.Now()
	out := recordReadingsOut{Context: o.contextOf(c, settings), Accepted: len(pushes), Meters: []Meter{}}
	for _, m := range meters {
		view, err := o.e.MeterView(ctx, m.ID, c.Lang)
		if err != nil {
			return out, err
		}
		out.Meters = append(out.Meters, meterOf(view, i18n.Of(c.Lang), now))
	}
	return out, nil
}

// sameRule reports whether two rules land on the same days.
func sameRule(a, b recur.Rule) bool {
	da, db := "", ""
	if a.Date != nil {
		da = a.Date.String()
	}
	if b.Date != nil {
		db = b.Date.String()
	}
	norm := func(c string) string {
		if c == "" {
			return recur.Solar
		}
		return c
	}
	return a.Freq == b.Freq && norm(a.Calendar) == norm(b.Calendar) && da == db && a.Weekday == b.Weekday &&
		a.Month == b.Month && a.Day == b.Day && max(a.Interval, 1) == max(b.Interval, 1)
}
