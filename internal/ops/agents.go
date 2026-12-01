package ops

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/itswl/quotapulse/internal/buildinfo"
	"github.com/itswl/quotapulse/internal/core"
	"github.com/itswl/quotapulse/internal/engine"
	"github.com/itswl/quotapulse/internal/store"
)

// Agents: who is here besides the person, what each may do, and who answers
// first. An agent learns about itself with whoami; the person — or an agent
// with admin — manages the rest.

// AgentView is an agent as anyone may see it: never its key.
type AgentView struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Kind        string   `json:"kind" jsonschema:"agent (decides and acts: can own incidents, answer first, propose) or integration (a script that reads or reports)"`
	Description string   `json:"description,omitempty"`
	Scopes      []string `json:"scopes" jsonschema:"what it may do directly: read, act, ingest, admin"`
	Propose     []string `json:"propose" jsonschema:"what it may only ask for: each such call becomes a proposal the person decides"`
	Enabled     bool     `json:"enabled"`
	KeyPrefix   string   `json:"key_prefix" jsonschema:"the start of its key, to tell keys apart"`
	// Responder says it answers first for new incidents.
	Responder  bool       `json:"responder" jsonschema:"it answers first for new incidents"`
	OpenWork   int        `json:"open_work" jsonschema:"open incidents it owns"`
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
	LastSeenAt *time.Time `json:"last_seen_at,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
}

func agentViewOf(a core.Agent, responder bool, work int) AgentView {
	return AgentView{
		ID: a.ID, Name: a.Name, Kind: a.Kind, Description: a.Description, Scopes: a.Scopes, Propose: a.Propose,
		Enabled: a.Enabled, KeyPrefix: a.Prefix, Responder: responder, OpenWork: work,
		ExpiresAt: a.ExpiresAt, LastSeenAt: a.LastSeenAt, CreatedAt: a.CreatedAt,
	}
}

func (o *Ops) agentView(ctx context.Context, a core.Agent, s core.Settings) (AgentView, error) {
	work, err := o.e.MyWork(ctx, a.Actor(""))
	if err != nil {
		return AgentView{}, err
	}
	return agentViewOf(a, s.Responder.Agent == a.ID, len(work)), nil
}

// findAgent resolves an id, or a name that matches exactly one agent.
func (o *Ops) findAgent(ctx context.Context, c *Call, ref string) (core.Agent, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return core.Agent{}, invalidf("agent is required: an id or a name from list_agents")
	}
	agents, err := o.e.Agents(ctx)
	if err != nil {
		return core.Agent{}, err
	}
	for _, a := range agents {
		if a.ID == ref || strings.EqualFold(a.Name, ref) {
			return a, nil
		}
	}
	return core.Agent{}, notFound("agent", ref, "see list_agents")
}

// ---------- whoami ----------

type whoamiIn struct{}

type grants struct {
	Direct     []string `json:"direct" jsonschema:"scopes you use directly"`
	ByProposal []string `json:"by_proposal" jsonschema:"scopes you may only propose under: the person approves or rejects each such call"`
}

type whoamiOut struct {
	Context
	Kind        string `json:"kind" jsonschema:"person or agent"`
	ID          string `json:"id"`
	Name        string `json:"name"`
	AgentKind   string `json:"agent_kind,omitempty" jsonschema:"agent or integration"`
	Description string `json:"description,omitempty"`
	Grants      grants `json:"grants"`
	// Responder says the caller answers first for new incidents.
	Responder bool `json:"responder" jsonschema:"you answer first: new incidents are yours, and the person hears only if you hand them over or do nothing in time"`
	// HoldMinutes is how long the person's channels wait for the responder.
	HoldMinutes int `json:"hold_minutes,omitempty" jsonschema:"as the first responder: how many minutes you have before the person is told"`
	OpenWork    int `json:"open_work" jsonschema:"open incidents that are yours"`
	Waiting     int `json:"waiting" jsonschema:"for an agent: your proposals not decided yet; for the person: proposals waiting for you"`
	// Operations is how many operations the caller can call.
	Operations int    `json:"operations" jsonschema:"how many operations you may call, directly or by proposal"`
	Language   string `json:"language" jsonschema:"the language the person reads: en or zh — speak it to them"`
	Version    string `json:"version"`
	Next       string `json:"next" jsonschema:"what to do now, in a sentence"`
}

func (o *Ops) whoami(ctx context.Context, c *Call, _ whoamiIn) (whoamiOut, error) {
	settings, err := o.e.Settings(ctx)
	if err != nil {
		return whoamiOut{}, err
	}
	l := c.l()
	out := whoamiOut{
		Context: o.contextOf(c, settings), Kind: c.Actor.Kind, ID: c.Actor.ID, Name: c.Actor.Name,
		Grants:   grants{Direct: []string{}, ByProposal: []string{}},
		Language: settings.Language, Version: buildinfo.Version, Operations: len(o.For(c.Principal)),
	}
	for _, scope := range core.Scopes {
		switch {
		case c.Principal.Allows(scope):
			out.Grants.Direct = append(out.Grants.Direct, scope)
		case c.Principal.Agent != nil && c.Principal.Agent.MayPropose(scope):
			out.Grants.ByProposal = append(out.Grants.ByProposal, scope)
		}
	}
	work, err := o.e.MyWork(ctx, c.Actor)
	if err != nil {
		return out, err
	}
	out.OpenWork = len(work)
	if a := c.Principal.Agent; a != nil {
		out.AgentKind, out.Description = a.Kind, a.Description
		out.Responder = settings.Responder.Agent == a.ID
		if out.Responder {
			out.HoldMinutes = settings.Responder.HoldMinutes
		}
		mine, err := o.e.Proposals(ctx, store.ProposalFilter{AgentID: a.ID, State: core.ProposalPending, Limit: 500})
		if err != nil {
			return out, err
		}
		out.Waiting = len(mine)
	} else {
		pending, err := o.e.Proposals(ctx, store.ProposalFilter{State: core.ProposalPending, Limit: 500})
		if err != nil {
			return out, err
		}
		out.Waiting = len(pending)
	}
	switch {
	case out.OpenWork > 0 || (out.Waiting > 0 && c.Principal.IsPerson()):
		out.Next = l.Pick("Something is waiting for you: call inbox.", "有事等你处理：调用 inbox。")
	case out.Responder:
		out.Next = l.Pick("You answer first. Call inbox, then changes with wait to sleep until the next incident.",
			"你负责先处理。先调用 inbox，再用带 wait 的 changes 等下一个事件。")
	default:
		out.Next = l.Pick("Call attention for the state of things, or inbox for what is yours.",
			"调用 attention 看整体情况，或 inbox 看归你的事。")
	}
	return out, nil
}

// ---------- the agents ----------

type listAgentsIn struct{}

type listAgentsOut struct {
	Agents []AgentView `json:"agents" jsonschema:"every agent and integration, by name; never their keys"`
}

func (o *Ops) listAgents(ctx context.Context, c *Call, _ listAgentsIn) (listAgentsOut, error) {
	agents, err := o.e.Agents(ctx)
	if err != nil {
		return listAgentsOut{}, err
	}
	settings, err := o.e.Settings(ctx)
	if err != nil {
		return listAgentsOut{}, err
	}
	out := listAgentsOut{Agents: []AgentView{}}
	for _, a := range agents {
		v, err := o.agentView(ctx, a, settings)
		if err != nil {
			return out, err
		}
		out.Agents = append(out.Agents, v)
	}
	return out, nil
}

type addAgentIn struct {
	Name        string   `json:"name"`
	Kind        string   `json:"kind,omitempty" jsonschema:"agent (the default) or integration, for a script that only reads or reports"`
	Description string   `json:"description,omitempty" jsonschema:"what it is and what it is for, for the person reading the log"`
	Scopes      []string `json:"scopes,omitempty" jsonschema:"what it may do directly: read, act, ingest, admin (admin carries them all)"`
	Propose     []string `json:"propose,omitempty" jsonschema:"what it may only ask for: each such call becomes a proposal the person decides. An agent only"`
	ExpiresAt   string   `json:"expires_at,omitempty" jsonschema:"RFC 3339; the key stops working then. It lives until rotated or removed when omitted"`
}

// connect is how to point an MCP client at QuotaPulse with a new key.
type connect struct {
	MCP map[string]any `json:"mcp" jsonschema:"an MCP client configuration with the key in it"`
	URL string         `json:"url" jsonschema:"the operations endpoint, for scripts: POST {url}/{operation}"`
}

type newAgentOut struct {
	Agent AgentView `json:"agent"`
	// Key is the agent's key, in this one answer only.
	Key     string  `json:"key" jsonschema:"the agent's key, shown this one time only: hand it on to the agent, and never store it anywhere else"`
	Connect connect `json:"connect" jsonschema:"how the agent connects with the key"`
}

func (o *Ops) connectWith(ctx context.Context, key string) connect {
	base := "https://<your QuotaPulse>"
	if s, err := o.e.Settings(ctx); err == nil && s.PublicURL != "" {
		base = strings.TrimRight(s.PublicURL, "/")
	}
	return connect{
		MCP: map[string]any{"mcpServers": map[string]any{"quotapulse": map[string]any{
			"type": "http", "url": base + "/mcp", "headers": map[string]string{"Authorization": "Bearer " + key},
		}}},
		URL: base + "/api/v1/ops",
	}
}

func expiryOf(text string) (*time.Time, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil, nil
	}
	at, err := time.Parse(time.RFC3339, text)
	if err != nil {
		return nil, invalidf("expires_at must be an RFC 3339 time in the future")
	}
	return &at, nil
}

func (o *Ops) addAgent(ctx context.Context, c *Call, in addAgentIn) (newAgentOut, error) {
	expires, err := expiryOf(in.ExpiresAt)
	if err != nil {
		return newAgentOut{}, err
	}
	input := engine.AgentInput{Name: &in.Name, Description: &in.Description, Scopes: &in.Scopes, Propose: &in.Propose, ExpiresAt: expires}
	if in.Scopes == nil {
		input.Scopes = &[]string{}
	}
	if in.Propose == nil {
		input.Propose = &[]string{}
	}
	if in.Kind != "" {
		input.Kind = &in.Kind
	}
	created, err := o.e.CreateAgent(ctx, input)
	if err != nil {
		return newAgentOut{}, err
	}
	c.About(core.SubjectAgent, created.ID, created.Name)
	settings, err := o.e.Settings(ctx)
	if err != nil {
		return newAgentOut{}, err
	}
	view, err := o.agentView(ctx, created.Agent, settings)
	if err != nil {
		return newAgentOut{}, err
	}
	return newAgentOut{Agent: view, Key: created.Key, Connect: o.connectWith(ctx, created.Key)}, nil
}

type updateAgentIn struct {
	Agent       string    `json:"agent" jsonschema:"the agent's id or name"`
	Name        *string   `json:"name,omitempty"`
	Kind        *string   `json:"kind,omitempty" jsonschema:"agent or integration"`
	Description *string   `json:"description,omitempty"`
	Scopes      *[]string `json:"scopes,omitempty" jsonschema:"what it may do directly, as a whole: replaces the old list"`
	Propose     *[]string `json:"propose,omitempty" jsonschema:"what it may only propose, as a whole: replaces the old list"`
	Enabled     *bool     `json:"enabled,omitempty" jsonschema:"false refuses its key but keeps it and its history"`
	ExpiresAt   *string   `json:"expires_at,omitempty" jsonschema:"RFC 3339, or empty to let the key live until rotated"`
}

type agentOut struct {
	Agent AgentView `json:"agent"`
}

func (o *Ops) updateAgent(ctx context.Context, c *Call, in updateAgentIn) (agentOut, error) {
	a, err := o.findAgent(ctx, c, in.Agent)
	if err != nil {
		return agentOut{}, err
	}
	c.About(core.SubjectAgent, a.ID, a.Name)
	input := engine.AgentInput{Name: in.Name, Kind: in.Kind, Description: in.Description, Scopes: in.Scopes, Propose: in.Propose, Enabled: in.Enabled}
	if in.ExpiresAt != nil {
		if strings.TrimSpace(*in.ExpiresAt) == "" {
			input.NoExpiry = true
		} else if input.ExpiresAt, err = expiryOf(*in.ExpiresAt); err != nil {
			return agentOut{}, err
		}
	}
	updated, err := o.e.UpdateAgent(ctx, a.ID, input)
	if err != nil {
		return agentOut{}, err
	}
	settings, err := o.e.Settings(ctx)
	if err != nil {
		return agentOut{}, err
	}
	view, err := o.agentView(ctx, updated, settings)
	return agentOut{Agent: view}, err
}

type agentRefIn struct {
	Agent string `json:"agent" jsonschema:"the agent's id or name"`
}

func (o *Ops) rotateAgentKey(ctx context.Context, c *Call, in agentRefIn) (newAgentOut, error) {
	a, err := o.findAgent(ctx, c, in.Agent)
	if err != nil {
		return newAgentOut{}, err
	}
	c.About(core.SubjectAgent, a.ID, a.Name)
	rotated, err := o.e.RotateKey(ctx, a.ID)
	if err != nil {
		return newAgentOut{}, err
	}
	settings, err := o.e.Settings(ctx)
	if err != nil {
		return newAgentOut{}, err
	}
	view, err := o.agentView(ctx, rotated.Agent, settings)
	if err != nil {
		return newAgentOut{}, err
	}
	return newAgentOut{Agent: view, Key: rotated.Key, Connect: o.connectWith(ctx, rotated.Key)}, nil
}

type removedOut struct {
	Removed bool `json:"removed"`
}

func (o *Ops) removeAgent(ctx context.Context, c *Call, in agentRefIn) (removedOut, error) {
	a, err := o.findAgent(ctx, c, in.Agent)
	if err != nil {
		return removedOut{}, err
	}
	if c.Principal.Agent != nil && c.Principal.Agent.ID == a.ID {
		return removedOut{}, invalidf("an agent cannot remove itself; ask the person")
	}
	c.About(core.SubjectAgent, a.ID, a.Name)
	if err := o.e.DeleteAgent(ctx, a.ID); err != nil {
		return removedOut{}, err
	}
	return removedOut{Removed: true}, nil
}

// raw is a value as JSON, for a log entry.
func raw(v any) json.RawMessage {
	out, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	return out
}
