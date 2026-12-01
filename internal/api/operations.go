package api

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/itswl/quotapulse/internal/core"
	"github.com/itswl/quotapulse/internal/engine"
	"github.com/itswl/quotapulse/internal/ops"
)

// The operations over HTTP: the catalog at GET /api/v1/ops, and any
// operation by name at POST /api/v1/ops/{name}, with its input as the body.
// It is the same interface MCP offers, for a script, a shell, or an agent
// without an MCP client.

// operation is an entry in the catalog as the endpoint lists it.
type operation struct {
	Name        string             `json:"name"`
	Title       string             `json:"title"`
	Summary     string             `json:"summary"`
	Group       string             `json:"group"`
	Scope       string             `json:"scope"`
	Effect      ops.Effect         `json:"effect"`
	Idempotent  bool               `json:"idempotent"`
	Rehearsable bool               `json:"rehearsable"`
	Audience    string             `json:"audience,omitempty"`
	Event       string             `json:"event,omitempty"`
	Grant       ops.Grant          `json:"grant" jsonschema:"how the caller may call it: direct, proposal, or empty for not at all"`
	Input       *jsonschema.Schema `json:"input"`
	Output      *jsonschema.Schema `json:"output,omitempty"`
}

func operationOf(op *ops.Op, p ops.Principal, lang string) operation {
	title := op.Title
	if lang == "zh" {
		title = op.TitleZH
	}
	return operation{
		Name: op.Name, Title: title, Summary: op.Summary, Group: op.Group, Scope: op.Scope, Effect: op.Effect,
		Idempotent: op.Idempotent, Rehearsable: op.Rehearsable(), Audience: string(op.Audience), Event: op.Event,
		Grant: p.GrantFor(op), Input: op.InputSchema(), Output: op.OutputSchema(),
	}
}

// handleCatalog lists the operations. By default only what the caller may
// call; ?all=1 lists everything, with the grant saying what is out of reach.
func (s *Server) handleCatalog(w http.ResponseWriter, r *http.Request) {
	p := principalOf(r)
	lang := language(r)
	list := s.Ops.For(p)
	if r.URL.Query().Get("all") == "1" {
		list = s.Ops.All()
	}
	out := make([]operation, 0, len(list))
	for _, op := range list {
		out = append(out, operationOf(op, p, lang))
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": out, "you": p.Actor})
}

func (s *Server) handleOperation(w http.ResponseWriter, r *http.Request) {
	op, ok := s.Ops.Lookup(r.PathValue("name"))
	if !ok {
		_, err := s.Ops.Do(r.Context(), principalOf(r), r.PathValue("name"), nil, ops.Options{})
		s.failWith(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, operationOf(op, principalOf(r), language(r)))
}

// handleCall carries out one operation. The answer is the operation's own,
// as it is; the outcome is in a header — done, rehearsed (dry_run) or
// proposed (202: the person decides) — so that a script can pipe a read
// straight into jq.
func (s *Server) handleCall(w http.ResponseWriter, r *http.Request) {
	limit := int64(maxBody)
	if r.PathValue("name") == "import_bundle" {
		limit = maxImportBody // a bundle carries history
	}
	raw, ok := readBodyLimited(w, r, limit)
	if !ok {
		return
	}
	if strings.TrimSpace(string(raw)) == "" {
		raw = []byte("{}")
	}
	result, err := s.Ops.Do(r.Context(), principalOf(r), r.PathValue("name"), raw, ops.Options{
		Lang: language(r), IdempotencyKey: strings.TrimSpace(r.Header.Get("Idempotency-Key")),
	})
	if err != nil {
		s.failWith(w, r, err)
		return
	}
	w.Header().Set("X-QuotaPulse-Outcome", result.Outcome)
	status := http.StatusOK
	if result.Outcome == ops.Proposed {
		status = http.StatusAccepted
	}
	writeJSON(w, status, result.Output)
}

// change carries out one of the dashboard's writes under its operation's
// name: checked against the caller's grants, in one transaction when the
// operation is, and written to the log with who did it and what changed.
// A nil answer is 204.
func (s *Server) change(w http.ResponseWriter, r *http.Request, op string, status int,
	fn func(ctx context.Context, c *ops.Call) (any, error)) {
	out, err := s.Ops.Run(r.Context(), principalOf(r), op, ops.Options{
		Lang: language(r), IdempotencyKey: strings.TrimSpace(r.Header.Get("Idempotency-Key")),
	}, fn)
	if err != nil {
		s.failWith(w, r, err)
		return
	}
	if out == nil || status == 0 {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	writeJSON(w, status, out)
}

// ---------- 1.x tokens, as agents ----------

// token is an agent in the shape the 1.x token endpoints answered with.
type token struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Prefix     string     `json:"prefix"`
	Scopes     []string   `json:"scopes"`
	ExpiresAt  *time.Time `json:"expires_at"`
	LastUsedAt *time.Time `json:"last_used_at"`
	CreatedAt  time.Time  `json:"created_at"`
	Secret     string     `json:"token,omitempty"`
}

func tokenOf(a core.Agent) token {
	return token{ID: a.ID, Name: a.Name, Prefix: a.Prefix, Scopes: a.Scopes, ExpiresAt: a.ExpiresAt,
		LastUsedAt: a.LastSeenAt, CreatedAt: a.CreatedAt}
}

func (s *Server) handleTokens(w http.ResponseWriter, r *http.Request) {
	agents, err := s.Engine.Agents(r.Context())
	if err != nil {
		s.failWith(w, r, err)
		return
	}
	out := make([]token, 0, len(agents))
	for _, a := range agents {
		out = append(out, tokenOf(a))
	}
	writeJSON(w, http.StatusOK, list(out))
}

func (s *Server) handleCreateToken(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name      string     `json:"name"`
		Scopes    []string   `json:"scopes"`
		ExpiresAt *time.Time `json:"expires_at"`
	}
	if !decode(w, r, &in) {
		return
	}
	s.change(w, r, "add_agent", http.StatusCreated, func(ctx context.Context, c *ops.Call) (any, error) {
		kind := core.AgentKindAgent
		if len(in.Scopes) == 1 && in.Scopes[0] == core.ScopeIngest {
			kind = core.AgentKindIntegration
		}
		created, err := s.Engine.CreateAgent(ctx, engine.AgentInput{Name: &in.Name, Kind: &kind, Scopes: &in.Scopes, ExpiresAt: in.ExpiresAt})
		if err != nil {
			return nil, err
		}
		c.About(core.SubjectAgent, created.ID, created.Name)
		out := tokenOf(created.Agent)
		out.Secret = created.Key
		return out, nil
	})
}

func (s *Server) handleDeleteToken(w http.ResponseWriter, r *http.Request) {
	s.change(w, r, "remove_agent", 0, func(ctx context.Context, c *ops.Call) (any, error) {
		a, err := s.Engine.Agent(ctx, r.PathValue("id"))
		if err != nil {
			return nil, err
		}
		c.About(core.SubjectAgent, a.ID, a.Name)
		return nil, s.Engine.DeleteAgent(ctx, a.ID)
	})
}
