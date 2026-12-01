package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/itswl/quotapulse/internal/core"
	"github.com/itswl/quotapulse/internal/secret"
)

const agentColumns = `id, name, kind, description, prefix, scopes, propose, enabled, expires_at, last_seen_at,
	cursor, created_at, updated_at`

func scanAgent(row interface{ Scan(...any) error }) (core.Agent, error) {
	var (
		a                 core.Agent
		scopes, propose   string
		enabled           int
		expires, lastSeen sql.NullInt64
		created, updated  int64
	)
	err := row.Scan(&a.ID, &a.Name, &a.Kind, &a.Description, &a.Prefix, &scopes, &propose, &enabled,
		&expires, &lastSeen, &a.Cursor, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return a, ErrNotFound
	}
	if err != nil {
		return a, err
	}
	_ = json.Unmarshal([]byte(scopes), &a.Scopes)
	_ = json.Unmarshal([]byte(propose), &a.Propose)
	if a.Scopes == nil {
		a.Scopes = []string{}
	}
	if a.Propose == nil {
		a.Propose = []string{}
	}
	a.Enabled = enabled != 0
	a.ExpiresAt, a.LastSeenAt = timePtr(expires), timePtr(lastSeen)
	a.CreatedAt, a.UpdatedAt = timeOf(created), timeOf(updated)
	return a, nil
}

// Agents lists every agent by name.
func (s *Store) Agents(ctx context.Context) ([]core.Agent, error) {
	rows, err := s.q(ctx).QueryContext(ctx, "SELECT "+agentColumns+" FROM agents ORDER BY name")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	agents := []core.Agent{}
	for rows.Next() {
		a, err := scanAgent(rows)
		if err != nil {
			return nil, err
		}
		agents = append(agents, a)
	}
	return agents, rows.Err()
}

// Agent loads one agent.
func (s *Store) Agent(ctx context.Context, id string) (core.Agent, error) {
	return scanAgent(s.q(ctx).QueryRowContext(ctx, "SELECT "+agentColumns+" FROM agents WHERE id = ?", id))
}

// CreateAgent stores a new agent with a fresh key and returns the key's
// plaintext, which is shown once and never stored.
func (s *Store) CreateAgent(ctx context.Context, a *core.Agent, now time.Time) (string, error) {
	plaintext := secret.NewToken()
	return plaintext, s.ImportAgent(ctx, a, plaintext, now)
}

// ImportAgent stores an agent whose key is chosen by the caller. A migration
// uses it so that keys already handed out keep working.
func (s *Store) ImportAgent(ctx context.Context, a *core.Agent, plaintext string, now time.Time) error {
	return s.insertAgent(ctx, a, secret.HashToken(plaintext), keyPrefix(plaintext), now)
}

// RestoreAgent stores an agent from its key's hash alone. A backup carries
// hashes, never keys, and restoring one must leave every key working.
func (s *Store) RestoreAgent(ctx context.Context, a *core.Agent, hash, prefix string, now time.Time) error {
	return s.insertAgent(ctx, a, hash, prefix, now)
}

func keyPrefix(plaintext string) string {
	runes := []rune(plaintext)
	return string(runes[:min(len(runes), 6)]) + "…"
}

func (s *Store) insertAgent(ctx context.Context, a *core.Agent, hash, prefix string, now time.Time) error {
	if a.ID == "" {
		a.ID = core.NewID("agt")
	}
	if a.Kind == "" {
		a.Kind = core.AgentKindAgent
	}
	if a.Scopes == nil {
		a.Scopes = []string{}
	}
	if a.Propose == nil {
		a.Propose = []string{}
	}
	a.Prefix = prefix
	a.CreatedAt = now.UTC().Truncate(time.Second)
	a.UpdatedAt = a.CreatedAt
	// A new agent's feed starts at the present: what happened before it was
	// made is history, not news.
	if err := s.q(ctx).QueryRowContext(ctx, "SELECT COALESCE(MAX(id), 0) FROM events").Scan(&a.Cursor); err != nil {
		return err
	}
	_, err := s.q(ctx).ExecContext(ctx, `INSERT INTO agents
		(id, name, kind, description, hash, prefix, scopes, propose, enabled, expires_at, cursor, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		a.ID, a.Name, a.Kind, a.Description, hash, a.Prefix, mustJSON(a.Scopes), mustJSON(a.Propose),
		boolInt(a.Enabled), unixPtr(a.ExpiresAt), a.Cursor, unix(a.CreatedAt), unix(a.UpdatedAt))
	return conflict(err)
}

// UpdateAgent saves what can change about an agent: its name, kind,
// description, grants, whether it is enabled, and its key's expiry.
func (s *Store) UpdateAgent(ctx context.Context, a core.Agent, now time.Time) error {
	return affected(s.q(ctx).ExecContext(ctx, `UPDATE agents SET
		name = ?, kind = ?, description = ?, scopes = ?, propose = ?, enabled = ?, expires_at = ?, updated_at = ?
		WHERE id = ?`,
		a.Name, a.Kind, a.Description, mustJSON(a.Scopes), mustJSON(a.Propose), boolInt(a.Enabled),
		unixPtr(a.ExpiresAt), unix(now), a.ID))
}

// RotateKey gives an agent a new key, which replaces the old one at once,
// and returns its plaintext.
func (s *Store) RotateKey(ctx context.Context, id string, now time.Time) (string, string, error) {
	plaintext := secret.NewToken()
	prefix := keyPrefix(plaintext)
	err := affected(s.q(ctx).ExecContext(ctx, "UPDATE agents SET hash = ?, prefix = ?, updated_at = ? WHERE id = ?",
		secret.HashToken(plaintext), prefix, unix(now), id))
	return plaintext, prefix, err
}

// SetCursor moves an agent's feed on to an event. It never moves back:
// two calls that overlap leave the furthest one.
func (s *Store) SetCursor(ctx context.Context, id string, cursor int64) error {
	_, err := s.q(ctx).ExecContext(ctx, "UPDATE agents SET cursor = MAX(cursor, ?) WHERE id = ?", cursor, id)
	return err
}

// AgentHashes maps agent IDs to their keys' hashes, for a backup.
func (s *Store) AgentHashes(ctx context.Context) (map[string]string, error) {
	rows, err := s.q(ctx).QueryContext(ctx, "SELECT id, hash FROM agents")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id, hash string
		if err := rows.Scan(&id, &hash); err != nil {
			return nil, err
		}
		out[id] = hash
	}
	return out, rows.Err()
}

// DeleteAgent removes an agent and so its key. What it did stays in the log
// under its name.
func (s *Store) DeleteAgent(ctx context.Context, id string) error {
	return affected(s.q(ctx).ExecContext(ctx, "DELETE FROM agents WHERE id = ?", id))
}

// lastSeenGranularity is how stale last_seen_at may be. An agent polling
// every few seconds should not turn every read into a write.
const lastSeenGranularity = time.Minute

// Authenticate finds the agent a key belongs to, if the key exists, has not
// expired and the agent is enabled, and notes that it was seen.
func (s *Store) Authenticate(ctx context.Context, plaintext string, now time.Time) (core.Agent, bool) {
	agent, ok := s.Resolve(ctx, plaintext, now)
	if ok {
		_ = s.Seen(ctx, agent, now)
	}
	return agent, ok
}

// Resolve finds the agent a key belongs to, if it may be used now, and
// writes nothing.
func (s *Store) Resolve(ctx context.Context, plaintext string, now time.Time) (core.Agent, bool) {
	if plaintext == "" {
		return core.Agent{}, false
	}
	agent, err := scanAgent(s.q(ctx).QueryRowContext(ctx,
		"SELECT "+agentColumns+" FROM agents WHERE hash = ?", secret.HashToken(plaintext)))
	if err != nil || agent.Expired(now) || !agent.Enabled {
		return core.Agent{}, false
	}
	return agent, true
}

// Seen notes that an agent used its key, at most once a minute.
func (s *Store) Seen(ctx context.Context, agent core.Agent, now time.Time) error {
	if agent.LastSeenAt != nil && now.Sub(*agent.LastSeenAt) < lastSeenGranularity {
		return nil
	}
	_, err := s.q(ctx).ExecContext(ctx, "UPDATE agents SET last_seen_at = ? WHERE id = ?", unix(now), agent.ID)
	return err
}
