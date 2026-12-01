// The shapes a tool answers with — incidents, dates, meters — and the small
// arithmetic that rounds them. They are shared by the read tools (reads.go,
// meters.go) and by the tools that change something (actions.go, dates.go,
// meters.go), so they live in a file of their own.
package ops

import (
	"context"
	"fmt"
	"time"

	"github.com/itswl/quotapulse/internal/core"
	"github.com/itswl/quotapulse/internal/engine"
	"github.com/itswl/quotapulse/internal/i18n"
	"github.com/itswl/quotapulse/internal/recur"
)

// Context says what moment and what time zone a result describes.
type Context struct {
	Now      time.Time `json:"now" jsonschema:"when this result was produced"`
	Timezone string    `json:"timezone" jsonschema:"the IANA time zone that dates and day boundaries are in"`
}

// contextOf is the Context of a result produced now.
func (o *Ops) contextOf(c *Call, settings core.Settings) Context {
	return Context{Now: o.e.Now().UTC(), Timezone: settings.Timezone}
}

// Incident is an open or past condition, told in words.
type Incident struct {
	ID           string     `json:"id"`
	Kind         string     `json:"kind" jsonschema:"level (a meter is running out), budget, stale, failing (an account cannot be read), due (a date is near), delivery (a notification channel keeps failing) or approval (an agent asks the person to approve a change)"`
	Severity     string     `json:"severity" jsonschema:"info, warning or critical"`
	State        string     `json:"state" jsonschema:"open or resolved"`
	Headline     string     `json:"headline"`
	Detail       string     `json:"detail,omitempty"`
	SubjectType  string     `json:"subject_type" jsonschema:"meter, account, reminder, channel or proposal"`
	SubjectID    string     `json:"subject_id"`
	OpenedAt     time.Time  `json:"opened_at"`
	ResolvedAt   *time.Time `json:"resolved_at,omitempty"`
	Acknowledged bool       `json:"acknowledged"`
	// Who owns it, and who acknowledged it.
	Assignee *core.Actor `json:"assignee,omitempty" jsonschema:"who owns the incident: the person or an agent; absent while nobody does"`
	AckedBy  *core.Actor `json:"acknowledged_by,omitempty" jsonschema:"who acknowledged it"`
	// Proposal is the change asked for, on an approval incident.
	Proposal string `json:"proposal,omitempty" jsonschema:"on an approval: the proposal waiting for the person"`
}

func incidentOf(v engine.IncidentView) Incident {
	out := Incident{
		ID: v.ID, Kind: v.Kind, Severity: string(v.Severity), State: v.State, Headline: v.Headline, Detail: v.Detail,
		SubjectType: v.SubjectType, SubjectID: v.SubjectID, OpenedAt: v.OpenedAt, ResolvedAt: v.ResolvedAt,
		Acknowledged: v.AckedAt != nil, Assignee: v.Assignee, AckedBy: v.AckedBy,
	}
	if v.Kind == core.IncidentApproval {
		out.Proposal = v.SubjectID
	}
	return out
}

// schedule is a recurrence rule as an object: the shape the HTTP API uses,
// and the one update_date takes.
type schedule struct {
	Freq     string `json:"freq" jsonschema:"once, weekly, monthly or yearly"`
	Calendar string `json:"calendar,omitempty" jsonschema:"lunar, or empty for the solar calendar; lunar works with monthly and yearly"`
	Date     string `json:"date,omitempty" jsonschema:"for once: the day, as YYYY-MM-DD. With interval above 1: the day to count from"`
	Weekday  int    `json:"weekday,omitempty" jsonschema:"for weekly: 1 is Monday, 7 is Sunday"`
	Month    int    `json:"month,omitempty" jsonschema:"for yearly: the month, 1-12 (a lunar month when calendar is lunar)"`
	Day      int    `json:"day,omitempty" jsonschema:"for monthly and yearly: the day of the month"`
	Interval int    `json:"interval,omitempty" jsonschema:"every N weeks, months or years; needs date to count from"`
	Since    int    `json:"since,omitempty" jsonschema:"the year it started — a birth year — so reminders can say which one it is"`
}

func scheduleOf(r recur.Rule) schedule {
	out := schedule{Freq: r.Freq, Calendar: r.Calendar, Weekday: r.Weekday, Month: r.Month, Day: r.Day, Interval: r.Interval, Since: r.Since}
	if r.Date != nil {
		out.Date = r.Date.String()
	}
	return out
}

// rule reads the schedule back as a rule.
func (s schedule) rule() (recur.Rule, error) {
	return ruleOf(s.Freq, s.Calendar, s.Date, s.Weekday, s.Month, s.Day, s.Interval, s.Since)
}

// Date is a reminder placed on the calendar.
type Date struct {
	ID       string   `json:"id"`
	Title    string   `json:"title"`
	Kind     string   `json:"kind" jsonschema:"renewal, birthday, anniversary, holiday, expiry or custom"`
	Next     string   `json:"next,omitempty" jsonschema:"the next occurrence, YYYY-MM-DD; absent when nothing is ahead"`
	Days     *int     `json:"days,omitempty" jsonschema:"days until the next occurrence; 0 is today"`
	Lunar    string   `json:"lunar,omitempty" jsonschema:"the lunar date of the next occurrence, for lunar rules"`
	Ordinal  int      `json:"ordinal,omitempty" jsonschema:"which one this is — the age at a birthday — when the starting year is known"`
	Rule     string   `json:"rule" jsonschema:"the rule in words"`
	Schedule schedule `json:"schedule" jsonschema:"the rule as fields, in the shape update_date takes"`
	Amount   *float64 `json:"amount,omitempty"`
	Currency string   `json:"currency,omitempty"`
	LeadDays []int    `json:"lead_days" jsonschema:"the days before the date on which to remind; 0 is the day itself, soonest last"`
	Group    string   `json:"group,omitempty"`
	Notes    string   `json:"notes,omitempty"`
	Enabled  bool     `json:"enabled" jsonschema:"a disabled date is not reminded about"`
	State    string   `json:"state" jsonschema:"upcoming, soon (inside its reminder window), today, snoozed, past or disabled"`
	// Handled is the occurrence, today or later, that was marked done and is
	// therefore being skipped.
	Handled string `json:"handled,omitempty" jsonschema:"the occurrence that was marked done and is being skipped, when it is today or later"`
	// Following are the occurrences after Next, for a preview of the rule.
	Following         []string `json:"following,omitempty" jsonschema:"the occurrences after the next one, at most three"`
	MonthlyAmount     *float64 `json:"monthly_amount,omitempty" jsonschema:"the amount spread over an average month, so plans that renew at different intervals can be compared"`
	NotificationsHeld string   `json:"notifications_held_until,omitempty" jsonschema:"reminders are held back until after this day"`
}

func (o *Ops) dateOf(c *Call, v engine.ReminderView) Date {
	out := Date{
		ID: v.ID, Title: v.Title, Kind: v.Kind, Days: v.Days, Ordinal: v.Ordinal, Rule: ruleInWords(v.Rule, i18n.Of(c.Lang)),
		Schedule: scheduleOf(v.Rule), Amount: v.Amount, Currency: v.Currency, State: v.State, Notes: v.Notes,
		LeadDays: v.LeadDays, Group: v.Group, Enabled: v.Enabled,
	}
	if out.LeadDays == nil {
		out.LeadDays = []int{}
	}
	if v.Next != nil {
		out.Next = v.Next.String()
	}
	if v.Lunar != nil {
		out.Lunar = v.Lunar.Label
	}
	if v.Handled != nil {
		out.Handled = v.Handled.String()
	}
	for _, d := range v.Following {
		out.Following = append(out.Following, d.String())
	}
	out.MonthlyAmount = rounded(v.MonthlyAmount)
	if v.SnoozedUntil != nil {
		out.NotificationsHeld = v.SnoozedUntil.String()
	}
	return out
}

// ruleInWords says a rule in a sentence, in the request's language.
func ruleInWords(r recur.Rule, l i18n.Lang) string {
	// every is "every month" or "every 3 months", with the unit given in
	// both languages: the English one is pluralised.
	every := func(en, zh string) string {
		if r.Interval > 1 {
			return l.Pick(fmt.Sprintf("every %d %ss", r.Interval, en), fmt.Sprintf("每 %d %s", r.Interval, zh))
		}
		return l.Pick("every "+en, "每"+zh)
	}
	lunar := ""
	if r.Calendar == recur.LunarCal {
		lunar = l.Pick("lunar ", "农历")
	}
	switch r.Freq {
	case recur.Once:
		return l.Pick("once on "+r.Date.String(), r.Date.String()+" 这一天")
	case recur.Weekly:
		days := []string{"", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday", "Sunday"}
		daysZH := []string{"", "一", "二", "三", "四", "五", "六", "日"}
		weekday := r.Weekday
		if weekday == 0 && r.Date != nil {
			weekday = r.Date.Weekday()
		}
		if l == i18n.ZH {
			if r.Interval > 1 {
				return fmt.Sprintf("每 %d 周的周%s", r.Interval, daysZH[weekday])
			}
			return "每周" + daysZH[weekday]
		}
		return every("week", "周") + " on " + days[weekday]
	case recur.Monthly:
		return l.Pick(
			fmt.Sprintf("%s on %sday %d", every("month", "月"), lunar, r.Day),
			fmt.Sprintf("%s%s %d 日", every("month", "月"), lunar, r.Day),
		)
	default:
		return l.Pick(
			fmt.Sprintf("%s on %smonth %d day %d", every("year", "年"), lunar, r.Month, r.Day),
			fmt.Sprintf("%s%s %d 月 %d 日", every("year", "年"), lunar, r.Month, r.Day),
		)
	}
}

// ruleOf builds a rule from the fields add_date and preview_date take.
func ruleOf(freq, calendar, date string, weekday, month, day, interval, since int) (recur.Rule, error) {
	r := recur.Rule{Freq: freq, Calendar: calendar, Weekday: weekday, Month: month, Day: day, Interval: interval, Since: since}
	if date != "" {
		on, err := recur.ParseDate(date)
		if err != nil {
			return r, &engine.InvalidError{Reason: err.Error()}
		}
		r.Date = &on
	}
	return r, nil
}

// topUp is money added to a balance.
type topUp struct {
	At     time.Time `json:"at"`
	Amount float64   `json:"amount" jsonschema:"in the meter's unit"`
}

// burst is a run of spend well above the usual pace.
type burst struct {
	WindowHours float64  `json:"window_hours" jsonschema:"over how long it was measured"`
	Spend       float64  `json:"spend" jsonschema:"in the meter's unit"`
	RatePerDay  float64  `json:"rate_per_day"`
	RunwayDays  float64  `json:"runway_days" jsonschema:"how long the balance would last at that pace"`
	Ratio       *float64 `json:"ratio,omitempty" jsonschema:"how many times the usual pace that is"`
}

// Meter is a meter with its forecast, flattened for reading.
type Meter struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Key      string   `json:"key" jsonschema:"the meter's stable key within its account, or the key it is reported under"`
	Account  string   `json:"account,omitempty" jsonschema:"the account it is read from; absent for a meter that is reported from outside"`
	Provider string   `json:"provider,omitempty"`
	Group    string   `json:"group,omitempty" jsonschema:"the group its account was put in"`
	Kind     string   `json:"kind" jsonschema:"balance (spent down and topped up), quota (an allowance that resets) or counter (a running total of spend)"`
	Unit     string   `json:"unit" jsonschema:"a currency code, % or a label such as calls"`
	Value    *float64 `json:"value,omitempty" jsonschema:"the current value: what is left of a balance or quota, the total so far of a counter"`
	Limit    *float64 `json:"limit,omitempty" jsonschema:"the size of a quota"`
	Status   string   `json:"status" jsonschema:"ok, warning, critical, failing (its account cannot be read; the value is the last one seen), pending (never read) or paused"`
	Headroom string   `json:"headroom" jsonschema:"ok, low, exhausted or unknown: whether it is safe to lean on this meter now"`
	Summary  string   `json:"summary" jsonschema:"the state in one sentence"`

	AccountStatus string     `json:"account_status,omitempty" jsonschema:"ok or failing: whether the account behind it can be read"`
	AccountError  string     `json:"account_error,omitempty" jsonschema:"why the account cannot be read, when it cannot"`
	Hidden        bool       `json:"hidden" jsonschema:"a hidden meter is not judged: nothing opens on it"`
	Muted         bool       `json:"muted" jsonschema:"notifications about it are held back right now"`
	MutedUntil    *time.Time `json:"muted_until,omitempty" jsonschema:"until when they are held back"`
	WindowSeconds *int64     `json:"window_seconds,omitempty" jsonschema:"how long a quota's window is"`
	// Effective is what is in force: the meter's own rule, or the default
	// from the settings.
	EffectiveRunwayDays float64 `json:"effective_runway_days" jsonschema:"days of runway that opens a warning, as in force; 0 when the rule is off"`
	EffectiveAnomaly    bool    `json:"effective_anomaly" jsonschema:"whether burst detection is in force"`

	RemainingPct *float64   `json:"remaining_pct,omitempty" jsonschema:"share of a quota that is left"`
	ResetsAt     *time.Time `json:"resets_at,omitempty" jsonschema:"when a quota resets"`
	ExhaustsAt   *time.Time `json:"exhausts_at,omitempty" jsonschema:"when a quota runs out at the current pace, if that is before it resets"`
	BurnPerDay   *float64   `json:"burn_per_day,omitempty" jsonschema:"expected spend per day, weighted towards recent days"`
	PeakPerDay   *float64   `json:"peak_per_day,omitempty" jsonschema:"the most spent in one day recently"`
	RunwayDays   *float64   `json:"runway_days,omitempty" jsonschema:"days a balance lasts at the expected burn; absent when nothing is being spent"`
	DepletesAt   *time.Time `json:"depletes_at,omitempty"`
	LastTopUp    *topUp     `json:"last_top_up,omitempty"`
	Bursts       []burst    `json:"bursts,omitempty" jsonschema:"recent runs of spend well above the usual pace"`
	MonthSpend   *float64   `json:"month_spend,omitempty" jsonschema:"spent so far this calendar month"`
	Confidence   string     `json:"forecast_confidence,omitempty" jsonschema:"none, low, medium or high: how much history the forecast rests on"`
	SampledAt    *time.Time `json:"sampled_at,omitempty"`
}

func meterOf(v engine.MeterView, l i18n.Lang, now time.Time) Meter {
	out := Meter{
		ID: v.ID, Name: v.Display, Key: v.Key, Kind: string(v.Kind), Unit: v.Unit, Value: v.Value, Limit: v.Limit,
		Status: v.Status, Headroom: "unknown", SampledAt: v.SampledAt,
		AccountStatus: accountStatus(v), Hidden: v.Hidden, Muted: v.Muted, MutedUntil: v.MutedUntil, WindowSeconds: v.Window,
		EffectiveRunwayDays: v.Effective.RunwayDays, EffectiveAnomaly: v.Effective.Anomaly,
	}
	if v.Account != nil {
		out.Account, out.Provider, out.Group = v.Account.Name, v.Account.Provider, v.Account.Group
		out.AccountError = v.Account.LastError
	}
	if v.Value == nil {
		out.Summary = l.Pick("No reading yet.", "还没有读数。")
		return out
	}
	amount := i18n.Amount(*v.Value, v.Unit)
	switch {
	case v.Quota != nil:
		q := v.Quota
		out.RemainingPct, out.ResetsAt, out.ExhaustsAt = &q.RemainingPct, v.ResetsAt, q.ExhaustsAt
		out.Headroom = "ok"
		switch {
		case q.RemainingPct <= 0:
			out.Headroom = "exhausted"
		case q.RemainingPct <= 10 || q.ExhaustsAt != nil:
			out.Headroom = "low"
		}
		out.Summary = l.Pick(amount+" left", "剩余 "+amount)
		if v.Limit != nil && v.Unit != "%" {
			out.Summary += l.Pick(" of ", "，上限 ") + i18n.Amount(*v.Limit, v.Unit)
		}
		if v.ResetsAt != nil && v.ResetsAt.After(now) {
			out.Summary += l.Pick(", resets in ", "，") + l.Span(v.ResetsAt.Sub(now)) + l.Pick("", "后重置")
		}
		out.Summary += l.Pick(".", "。")
	case v.Forecast != nil && v.Kind == core.Balance:
		fc := v.Forecast
		out.Confidence, out.RunwayDays, out.DepletesAt = fc.Confidence, fc.RunwayDays, fc.DepletesAt
		if fc.Confidence != "none" {
			out.BurnPerDay, out.PeakPerDay = &fc.Burn, &fc.Peak
		}
		if fc.LastTopUp != nil {
			out.LastTopUp = &topUp{At: fc.LastTopUp.At.UTC(), Amount: round2(fc.LastTopUp.Amount)}
		}
		for _, b := range fc.Bursts {
			out.Bursts = append(out.Bursts, burst{
				WindowHours: b.WindowHours, Spend: round2(b.Spend), RatePerDay: round2(b.RatePerDay),
				RunwayDays: round2(b.RunwayDays), Ratio: rounded(b.Ratio),
			})
		}
		out.Headroom = "ok"
		switch {
		case *v.Value <= 0:
			out.Headroom = "exhausted"
		case v.Status == "critical" || v.Status == "warning":
			out.Headroom = "low"
		}
		out.Summary = l.Pick(amount+" left", "剩余 "+amount)
		if fc.RunwayDays != nil {
			out.Summary += l.Pick(", about ", "，按近期用量约可用 ") + l.Days(*fc.RunwayDays) + l.Pick(" at the recent pace", "")
		}
		out.Summary += l.Pick(".", "。")
	default:
		out.Summary = l.Pick(amount+" so far.", "目前累计 "+amount+"。")
		if v.Forecast != nil && v.Forecast.Confidence != "none" {
			out.Confidence, out.BurnPerDay = v.Forecast.Confidence, &v.Forecast.Burn
		}
	}
	if v.Month != nil && v.Kind != core.Quota {
		out.MonthSpend = &v.Month.Spend
	}
	// A meter that cannot be read right now is not known to be fine.
	if v.Status == "failing" || v.Status == "paused" {
		out.Headroom = "unknown"
		out.Summary += l.Pick(" Its account cannot be read right now; this is the last value seen.", " 其账户当前读不到，这是最后一次读到的值。")
	}
	return out
}

// accountStatus says in one word whether the account behind a meter can be
// read. A disabled account is paused rather than failing.
func accountStatus(v engine.MeterView) string {
	if v.Account == nil {
		return ""
	}
	if v.Status == "paused" {
		return "paused"
	}
	return v.Account.Status
}

// ---------- a date, and the moment it describes ----------

type dateOut struct {
	Context
	Date Date `json:"date"`
}

func (o *Ops) dateResult(ctx context.Context, c *Call, view engine.ReminderView) (dateOut, error) {
	return o.dated(ctx, c, o.dateOf(c, view))
}

// dated wraps a date with the moment it describes.
func (o *Ops) dated(ctx context.Context, c *Call, d Date) (dateOut, error) {
	settings, err := o.e.Settings(ctx)
	if err != nil {
		return dateOut{}, err
	}
	return dateOut{Context: o.contextOf(c, settings), Date: d}, nil
}

// ---------- numbers ----------

func round2(v float64) float64 {
	return float64(int64(v*100+0.5*sign(v))) / 100
}

func sign(v float64) float64 {
	if v < 0 {
		return -1
	}
	return 1
}

func rounded(v *float64) *float64 {
	if v == nil {
		return nil
	}
	r := round2(*v)
	return &r
}
