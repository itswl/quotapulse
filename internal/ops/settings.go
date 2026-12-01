package ops

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"

	"github.com/itswl/quotapulse/internal/buildinfo"
	"github.com/itswl/quotapulse/internal/bundle"
	"github.com/itswl/quotapulse/internal/core"
	"github.com/itswl/quotapulse/internal/engine"
	"github.com/itswl/quotapulse/internal/provider"
	"github.com/itswl/quotapulse/internal/runtime"
	"github.com/itswl/quotapulse/internal/store"
)

// ---------- settings ----------

type settingsOut struct {
	Context
	Settings core.Settings `json:"settings"`
}

func (o *Ops) getSettings(ctx context.Context, c *Call, _ noIn) (settingsOut, error) {
	settings, err := o.e.Settings(ctx)
	if err != nil {
		return settingsOut{}, err
	}
	return settingsOut{Context: o.contextOf(c, settings), Settings: settings}, nil
}

// updateSettingsIn is a partial update of the settings: a field left out
// keeps its value.
type updateSettingsIn struct {
	Timezone       *string             `json:"timezone,omitempty" jsonschema:"an IANA time zone. It decides what today is: day boundaries, the reminder time, quiet hours"`
	Language       *string             `json:"language,omitempty" jsonschema:"en or zh: the language notifications are written in"`
	BaseCurrency   *string             `json:"base_currency,omitempty" jsonschema:"a three-letter code; monetary totals are converted to it"`
	FX             *map[string]float64 `json:"fx,omitempty" jsonschema:"exchange rates: one unit of the key is worth this much of the base currency. Replaced as a whole when sent, so send {} to clear them"`
	SampleSeconds  *int                `json:"sample_seconds,omitempty" jsonschema:"how often accounts are read, unless one says otherwise"`
	RunwayDays     *float64            `json:"runway_days,omitempty" jsonschema:"the default lead time, in days, for a running-out warning"`
	Anomaly        *bool               `json:"anomaly,omitempty" jsonschema:"burst detection on by default"`
	ReminderTime   *string             `json:"reminder_time,omitempty" jsonschema:"the local time of day date reminders go out, HH:MM"`
	Quiet          *core.QuietHours    `json:"quiet,omitempty" jsonschema:"holds back everything that is not critical between start and end, local time, across midnight if need be. Replaced as a whole when sent"`
	Digest         *core.Digest        `json:"digest,omitempty" jsonschema:"the periodic summary: enabled; weekday, 0 for every day or 1 (Monday) to 7 (Sunday); and time, HH:MM. Replaced as a whole when sent"`
	RenotifyHours  *int                `json:"renotify_hours,omitempty" jsonschema:"how often an unacknowledged critical incident repeats its notification; 0 never"`
	NotifyResolved *bool               `json:"notify_resolved,omitempty" jsonschema:"send a message when something recovers"`
	RetentionDays  *int                `json:"retention_days,omitempty" jsonschema:"how long readings and closed incidents are kept"`
	UpcomingDays   *int                `json:"upcoming_days,omitempty" jsonschema:"how far ahead the overview looks for dates"`
	PublicURL      *string             `json:"public_url,omitempty" jsonschema:"where the dashboard is reachable; notifications link to it"`
	// Responder is who answers first, by name or id; empty for nobody.
	Responder   *string `json:"responder,omitempty" jsonschema:"the agent that answers first for new incidents, by name or id; empty for nobody. It must be an agent with the act scope"`
	HoldMinutes *int    `json:"hold_minutes,omitempty" jsonschema:"how many minutes the person's channels wait for the first responder, 1-240"`
}

func (o *Ops) updateSettings(ctx context.Context, c *Call, in updateSettingsIn) (settingsOut, error) {
	if in.Timezone == nil && in.Language == nil && in.BaseCurrency == nil && in.FX == nil && in.SampleSeconds == nil &&
		in.RunwayDays == nil && in.Anomaly == nil && in.ReminderTime == nil && in.Quiet == nil && in.Digest == nil &&
		in.RenotifyHours == nil && in.NotifyResolved == nil && in.RetentionDays == nil && in.UpcomingDays == nil && in.PublicURL == nil &&
		in.Responder == nil && in.HoldMinutes == nil {
		return settingsOut{}, &engine.InvalidError{Reason: "nothing to change: give at least one setting"}
	}
	current, err := o.e.Settings(ctx)
	if err != nil {
		return settingsOut{}, err
	}
	s := current
	if in.Timezone != nil {
		s.Timezone = *in.Timezone
	}
	if in.Language != nil {
		s.Language = *in.Language
	}
	if in.BaseCurrency != nil {
		s.BaseCurrency = *in.BaseCurrency
	}
	if in.FX != nil {
		s.FX = *in.FX
		if s.FX == nil {
			s.FX = map[string]float64{}
		}
	}
	if in.SampleSeconds != nil {
		s.SampleSeconds = *in.SampleSeconds
	}
	if in.RunwayDays != nil {
		s.RunwayDays = *in.RunwayDays
	}
	if in.Anomaly != nil {
		s.Anomaly = *in.Anomaly
	}
	if in.ReminderTime != nil {
		s.ReminderTime = *in.ReminderTime
	}
	if in.Quiet != nil {
		s.Quiet = *in.Quiet
	}
	if in.Digest != nil {
		s.Digest = *in.Digest
	}
	if in.RenotifyHours != nil {
		s.RenotifyHours = *in.RenotifyHours
	}
	if in.NotifyResolved != nil {
		s.NotifyResolved = *in.NotifyResolved
	}
	if in.RetentionDays != nil {
		s.RetentionDays = *in.RetentionDays
	}
	if in.UpcomingDays != nil {
		s.UpcomingDays = *in.UpcomingDays
	}
	if in.PublicURL != nil {
		s.PublicURL = *in.PublicURL
	}
	if in.Responder != nil {
		s.Responder.Agent = ""
		if strings.TrimSpace(*in.Responder) != "" {
			a, err := o.findAgent(ctx, c, *in.Responder)
			if err != nil {
				return settingsOut{}, err
			}
			s.Responder.Agent = a.ID
		}
	}
	if in.HoldMinutes != nil {
		s.Responder.HoldMinutes = *in.HoldMinutes
	}
	c.About(core.SubjectSettings, "", "settings")
	saved, err := o.e.UpdateSettings(ctx, s)
	if err != nil {
		return settingsOut{}, err
	}
	return settingsOut{Context: o.contextOf(c, saved), Settings: saved}, nil
}

// ---------- provider definitions ----------

type listProvidersOut struct {
	Providers []provider.Definition `json:"providers" jsonschema:"the built-in catalog and the user's own definitions; each names the credential fields an account of that provider needs"`
}

func (o *Ops) listProviders(ctx context.Context, c *Call, _ noIn) (listProvidersOut, error) {
	definitions, err := o.e.Definitions(ctx)
	if err != nil {
		return listProvidersOut{}, err
	}
	if definitions == nil {
		definitions = []provider.Definition{}
	}
	return listProvidersOut{Providers: definitions}, nil
}

type saveProviderIn struct {
	Definition map[string]any `json:"definition" jsonschema:"the whole definition, in the shape list_providers shows. Its id is the key it is saved under; a built-in id is refused, so save a changed copy of a built-in one under another id. Fields that are not part of a definition are refused"`
}

type providerOut struct {
	Context
	Definition provider.Definition `json:"definition"`
}

// definitionOf reads a provider definition out of what an agent sent. The
// object is free-form in the tool's schema — a definition is too deep to
// spell out there, and list_providers already shows the shape — but it is
// read strictly: a field that is not part of a definition is refused, as
// the HTTP API refuses it.
func definitionOf(raw map[string]any) (provider.Definition, error) {
	var def provider.Definition
	encoded, err := json.Marshal(raw)
	if err != nil {
		return def, &engine.InvalidError{Reason: "definition must be a JSON object"}
	}
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&def); err != nil {
		return def, &engine.InvalidError{Reason: "definition is not shaped like one: " + err.Error()}
	}
	return def, nil
}

func (o *Ops) saveProvider(ctx context.Context, c *Call, in saveProviderIn) (providerOut, error) {
	def, err := definitionOf(in.Definition)
	if err != nil {
		return providerOut{}, err
	}
	c.About(core.SubjectProvider, strings.TrimSpace(def.ID), orText(def.Name, def.ID))
	saved, err := o.e.SaveProvider(ctx, def)
	if err != nil {
		return providerOut{}, err
	}
	settings, err := o.e.Settings(ctx)
	if err != nil {
		return providerOut{}, err
	}
	return providerOut{Context: o.contextOf(c, settings), Definition: saved}, nil
}

type deleteProviderIn struct {
	Provider string `json:"provider" jsonschema:"the definition's id; a built-in provider cannot be deleted"`
}

func (o *Ops) deleteProvider(ctx context.Context, c *Call, in deleteProviderIn) (deletedOut, error) {
	ref := strings.TrimSpace(in.Provider)
	if ref == "" {
		return deletedOut{}, &engine.InvalidError{Reason: "provider is required: a definition's id from list_providers"}
	}
	c.About(core.SubjectProvider, ref, ref)
	if err := o.e.DeleteProvider(ctx, ref); err != nil {
		return deletedOut{}, err
	}
	return deletedOut{Deleted: true}, nil
}

// ---------- system ----------

type systemOut struct {
	Context
	Version            string        `json:"version"`
	Demo               bool          `json:"demo" jsonschema:"true when this instance runs on generated data"`
	NotificationsMuted bool          `json:"notifications_muted" jsonschema:"true while notifications are recorded but not sent"`
	Stats              store.Stats   `json:"stats" jsonschema:"how much is stored"`
	Jobs               []runtime.Job `json:"jobs" jsonschema:"the background loops: when each last ran, whether it failed, and how often it is due"`
}

func (o *Ops) getSystem(ctx context.Context, c *Call, _ noIn) (systemOut, error) {
	stats, err := o.e.Store().Stats(ctx)
	if err != nil {
		return systemOut{}, err
	}
	settings, err := o.e.Settings(ctx)
	if err != nil {
		return systemOut{}, err
	}
	jobs := []runtime.Job{}
	if o.runner != nil {
		jobs = o.runner.Jobs()
	}
	return systemOut{
		Context: o.contextOf(c, settings), Version: buildinfo.Version, Demo: o.demo,
		NotificationsMuted: o.e.Muted(), Stats: stats, Jobs: jobs,
	}, nil
}

type backupOut struct {
	Context
	Path string `json:"path" jsonschema:"the backup file, on the server"`
}

func (o *Ops) backupNow(ctx context.Context, c *Call, _ noIn) (backupOut, error) {
	c.About(core.SubjectSystem, "", "backup")
	if o.runner == nil {
		return backupOut{}, &engine.InvalidError{Reason: "backups are not available here"}
	}
	path, err := o.runner.Backup(ctx)
	if err != nil {
		return backupOut{}, err
	}
	settings, err := o.e.Settings(ctx)
	if err != nil {
		return backupOut{}, err
	}
	return backupOut{Context: o.contextOf(c, settings), Path: path}, nil
}

// ---------- export and import ----------

type exportBundleIn struct {
	Secrets bool `json:"secrets,omitempty" jsonschema:"include credentials and channel settings in the clear. The bundle is then as sensitive as the database: pass it on, do not store it"`
	History bool `json:"history,omitempty" jsonschema:"include the meter readings and the closed incidents; left out by default, as they are large"`
}

// exportBundleOut is a bundle, the same file the dashboard's export gives.
// It is passed on as it was built: a bundle holds raw JSON inside, which
// has no shape worth spelling out in a schema.
type exportBundleOut struct {
	Context
	Bundle map[string]any `json:"bundle" jsonschema:"the bundle, exactly as the export file holds it"`
}

func (o *Ops) exportBundle(ctx context.Context, c *Call, in exportBundleIn) (exportBundleOut, error) {
	exported, err := bundle.Export(ctx, o.e, bundle.ExportOptions{Secrets: in.Secrets, History: in.History, Source: "quotapulse " + buildinfo.Version})
	if err != nil {
		return exportBundleOut{}, err
	}
	raw, err := json.Marshal(exported)
	if err != nil {
		return exportBundleOut{}, err
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return exportBundleOut{}, err
	}
	settings, err := o.e.Settings(ctx)
	if err != nil {
		return exportBundleOut{}, err
	}
	return exportBundleOut{Context: o.contextOf(c, settings), Bundle: out}, nil
}

type importBundleIn struct {
	Bundle       map[string]any `json:"bundle" jsonschema:"the contents of an export file"`
	WithSettings bool           `json:"with_settings,omitempty" jsonschema:"also apply its settings. Usually wanted only on an empty install: an import into a running one should not move its time zone"`
}

// importBundleOut reports what was created and what was skipped because it
// already existed.
type importBundleOut struct {
	Context
	bundle.Report
}

func (o *Ops) importBundle(ctx context.Context, c *Call, in importBundleIn) (importBundleOut, error) {
	c.About(core.SubjectSystem, "", "import")
	if in.Bundle == nil {
		return importBundleOut{}, &engine.InvalidError{Reason: "bundle is required: the contents of an export file"}
	}
	raw, err := json.Marshal(in.Bundle)
	if err != nil {
		return importBundleOut{}, &engine.InvalidError{Reason: "bundle must be a JSON object"}
	}
	parsed, err := bundle.Parse(raw)
	if err != nil {
		return importBundleOut{}, &engine.InvalidError{Reason: err.Error()}
	}
	report, err := bundle.Import(ctx, o.e, parsed, bundle.ImportOptions{Settings: in.WithSettings})
	if err != nil {
		return importBundleOut{}, err
	}
	settings, err := o.e.Settings(ctx)
	if err != nil {
		return importBundleOut{}, err
	}
	return importBundleOut{Context: o.contextOf(c, settings), Report: report}, nil
}
