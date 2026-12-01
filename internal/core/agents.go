package core

import (
	"encoding/json"
	"slices"
	"time"
)

// Agents and people work QuotaPulse side by side. Each is an Actor: the
// person who owns the install and signs in to the dashboard, an agent that
// acts through its own key, or QuotaPulse itself. Whatever anyone changes is
// written down with who did it, through which door, and why — in one log
// that the dashboard shows as history and an agent reads as its feed.

// Actor kinds.
const (
	// ActorPerson is the owner, signed in to the dashboard. QuotaPulse is
	// a single-person tool: there is one.
	ActorPerson = "person"
	// ActorAgent is an agent or an integration, known by its key.
	ActorAgent = "agent"
	// ActorSystem is QuotaPulse itself: an incident that opens because a
	// balance fell, a proposal that expires.
	ActorSystem = "system"
)

// The doors an actor comes through.
const (
	ViaDashboard = "dashboard"
	ViaMCP       = "mcp"
	ViaAPI       = "api"
	ViaSystem    = "system"
)

// OwnerID is the person's actor ID.
const OwnerID = "owner"

// Actor is who did something.
type Actor struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
	// Name is the actor's name at the time: an agent's, "owner" for the
	// person, "QuotaPulse" for the system.
	Name string `json:"name"`
	Via  string `json:"via,omitempty"`
}

// Owner is the person, through a door.
func Owner(via string) Actor { return Actor{Kind: ActorPerson, ID: OwnerID, Name: OwnerID, Via: via} }

// System is QuotaPulse acting on its own.
var System = Actor{Kind: ActorSystem, ID: "quotapulse", Name: "QuotaPulse", Via: ViaSystem}

func (a Actor) IsPerson() bool { return a.Kind == ActorPerson }
func (a Actor) IsAgent() bool  { return a.Kind == ActorAgent }
func (a Actor) IsZero() bool   { return a.Kind == "" }

// Same reports whether two actors are the same one, whatever door each came
// through.
func (a Actor) Same(b Actor) bool { return a.Kind == b.Kind && a.ID == b.ID }

// Ref is the actor without the door: what an incident remembers about who
// owns it or acknowledged it.
func (a Actor) Ref() Actor { a.Via = ""; return a }

// ---------- agents ----------

// Agent kinds.
const (
	// AgentKindAgent decides and acts: it can own incidents, be the first
	// responder, and propose changes.
	AgentKindAgent = "agent"
	// AgentKindIntegration is a script, a scraper, a reporter: it reads or
	// reports and owns nothing.
	AgentKindIntegration = "integration"
)

// AgentKinds lists the kinds.
var AgentKinds = []string{AgentKindAgent, AgentKindIntegration}

// Agent is an identity that acts through a key of its own: an AI agent, or
// an integration such as a reporting script. Only the key's hash is kept.
//
// What an agent may do is its grants: Scopes it may use directly, and
// Propose — scopes it may use only by proposal, each call becoming a change
// the person approves or rejects.
type Agent struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Kind        string   `json:"kind"`
	Description string   `json:"description"`
	Scopes      []string `json:"scopes"`
	Propose     []string `json:"propose"`
	// Enabled false keeps the agent and its history but refuses its key.
	Enabled bool `json:"enabled"`
	// Prefix is the start of the key, to tell keys apart.
	Prefix     string     `json:"prefix"`
	ExpiresAt  *time.Time `json:"expires_at"`
	LastSeenAt *time.Time `json:"last_seen_at"`
	// Cursor is the last event the agent was shown by the change feed.
	Cursor    int64     `json:"cursor"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Allows reports whether the agent may use a scope directly; admin carries
// them all.
func (a Agent) Allows(scope string) bool {
	return slices.Contains(a.Scopes, scope) || slices.Contains(a.Scopes, ScopeAdmin)
}

// MayPropose reports whether the agent may ask for a scope's changes by
// proposal: it holds the scope, or admin, by proposal and not directly.
func (a Agent) MayPropose(scope string) bool {
	if a.Allows(scope) {
		return false
	}
	return slices.Contains(a.Propose, scope) || slices.Contains(a.Propose, ScopeAdmin)
}

// Expired reports whether the agent's key is past its expiry.
func (a Agent) Expired(now time.Time) bool {
	return a.ExpiresAt != nil && !now.Before(*a.ExpiresAt)
}

// Actor is the agent acting through a door.
func (a Agent) Actor(via string) Actor {
	return Actor{Kind: ActorAgent, ID: a.ID, Name: a.Name, Via: via}
}

// ---------- the log ----------

// Event types. The first word is what it is about.
const (
	EventIncidentOpened         = "incident.opened"
	EventIncidentEscalated      = "incident.escalated"
	EventIncidentResolved       = "incident.resolved"
	EventIncidentAcknowledged   = "incident.acknowledged"
	EventIncidentUnacknowledged = "incident.unacknowledged"
	EventIncidentAssigned       = "incident.assigned"
	EventIncidentHandedOver     = "incident.handed_over"
	EventIncidentNoted          = "incident.noted"

	EventProposalCreated   = "proposal.created"
	EventProposalApproved  = "proposal.approved"
	EventProposalRejected  = "proposal.rejected"
	EventProposalWithdrawn = "proposal.withdrawn"
	EventProposalExpired   = "proposal.expired"
	EventProposalFailed    = "proposal.failed"
)

// Event is one entry in the log: something that happened, who made it
// happen, and what it was about. Its ID orders the log and is the cursor an
// agent reads it by.
type Event struct {
	ID    int64     `json:"id"`
	At    time.Time `json:"at"`
	Type  string    `json:"type"`
	Actor Actor     `json:"actor"`
	// The subject is what the event is about, and its name at the time.
	SubjectType string `json:"subject_type"`
	SubjectID   string `json:"subject_id"`
	SubjectName string `json:"subject_name"`
	// IncidentID ties the event to an incident's timeline.
	IncidentID string `json:"incident_id"`
	// Note is what the actor said: a reason, a note left for the next one.
	Note string         `json:"note"`
	Data map[string]any `json:"data"`
}

// ---------- proposals ----------

// Proposal states.
const (
	ProposalPending   = "pending"
	ProposalApproved  = "approved" // and carried out
	ProposalFailed    = "failed"   // approved, but the change could not be made
	ProposalRejected  = "rejected"
	ProposalWithdrawn = "withdrawn"
	ProposalExpired   = "expired"
)

// ProposalLife is how long a proposal waits for the person.
const ProposalLife = 7 * 24 * time.Hour

// Proposal is a change an agent asked for and the person decides on: an
// operation and its input, what it would do, and how it ended.
type Proposal struct {
	ID string `json:"id"`
	// Op is the operation, by name, and Input what it is called with. The
	// input may carry a credential: it is kept sealed and shown masked.
	Op     string          `json:"op"`
	Input  json.RawMessage `json:"-"`
	Reason string          `json:"reason"`
	Agent  Actor           `json:"agent"`

	SubjectType string `json:"subject_type"`
	SubjectID   string `json:"subject_id"`
	SubjectName string `json:"subject_name"`
	// Preview is what the change would do, rehearsed when it was proposed.
	Preview map[string]any `json:"preview"`

	State        string     `json:"state"`
	DecidedBy    *Actor     `json:"decided_by"`
	DecidedAt    *time.Time `json:"decided_at"`
	DecisionNote string     `json:"decision_note"`
	// Result is what the operation answered when it was carried out, or
	// Error why it could not be.
	Result json.RawMessage `json:"result,omitempty"`
	Error  string          `json:"error,omitempty"`

	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

// Open reports whether the proposal is still waiting for a decision.
func (p Proposal) Open() bool { return p.State == ProposalPending }

// ---------- the first responder ----------

// Responder names the agent that answers first. While one is set, a new
// operational incident is assigned to it, and the person's channels hold
// back for HoldMinutes: if the agent deals with it, nobody is woken; if it
// hands the incident over, or does nothing, the person is told as before.
// A critical incident always reaches the person at once.
type Responder struct {
	// Agent is the agent's ID; empty when nobody answers first.
	Agent       string `json:"agent"`
	HoldMinutes int    `json:"hold_minutes"`
}

// Hold is how long the person's channels wait for the responder.
func (r Responder) Hold() time.Duration { return time.Duration(r.HoldMinutes) * time.Minute }

// RespondsTo reports whether the responder answers first for an incident
// kind: the operational ones. A date reminder is the person's own, at the
// hour they chose; an approval is for the person by definition.
func RespondsTo(kind string) bool {
	switch kind {
	case IncidentLevel, IncidentBudget, IncidentStale, IncidentFailing, IncidentDelivery:
		return true
	}
	return false
}
