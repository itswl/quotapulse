package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/itswl/quotapulse/internal/core"
)

const proposalColumns = `id, op, input, reason, agent_id, agent_name, subject_type, subject_id, subject_name,
	preview, state, decided_by, decided_at, decision_note, result, error, created_at, updated_at, expires_at`

func (s *Store) scanProposal(row interface{ Scan(...any) error }) (core.Proposal, error) {
	var (
		p                           core.Proposal
		sealed, result              []byte
		preview, decidedBy          string
		decided                     sql.NullInt64
		created, updated, expiresAt int64
	)
	err := row.Scan(&p.ID, &p.Op, &sealed, &p.Reason, &p.Agent.ID, &p.Agent.Name, &p.SubjectType, &p.SubjectID,
		&p.SubjectName, &preview, &p.State, &decidedBy, &decided, &p.DecisionNote, &result, &p.Error,
		&created, &updated, &expiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return p, ErrNotFound
	}
	if err != nil {
		return p, err
	}
	p.Agent.Kind = core.ActorAgent
	// An input sealed under another key cannot be carried out; the proposal
	// still shows, with its preview, and can be rejected.
	var input json.RawMessage
	if err := s.keys.OpenJSON(sealed, &input); err == nil {
		p.Input = input
	}
	p.Preview = map[string]any{}
	_ = json.Unmarshal([]byte(preview), &p.Preview)
	p.DecidedBy, p.DecidedAt = actorOf(decidedBy), timePtr(decided)
	p.Result = s.openResult(result)
	p.CreatedAt, p.UpdatedAt, p.ExpiresAt = timeOf(created), timeOf(updated), timeOf(expiresAt)
	return p, nil
}

// SaveProposal stores a new proposal. Its input is sealed: a proposal to
// add an account carries the account's credential.
func (s *Store) SaveProposal(ctx context.Context, p *core.Proposal) error {
	if p.ID == "" {
		p.ID = core.NewID("prp")
	}
	input := p.Input
	if input == nil {
		input = json.RawMessage("{}")
	}
	sealed, err := s.keys.SealJSON(input)
	if err != nil {
		return err
	}
	if p.Preview == nil {
		p.Preview = map[string]any{}
	}
	result, err := s.sealResult(p.Result)
	if err != nil {
		return err
	}
	_, err = s.q(ctx).ExecContext(ctx, `INSERT INTO proposals (`+proposalColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		p.ID, p.Op, sealed, p.Reason, p.Agent.ID, p.Agent.Name, p.SubjectType, p.SubjectID, p.SubjectName,
		mustJSON(p.Preview), p.State, actorText(p.DecidedBy), unixPtr(p.DecidedAt), p.DecisionNote, result, p.Error,
		unix(p.CreatedAt), unix(p.UpdatedAt), unix(p.ExpiresAt))
	return err
}

// DecideProposal moves a proposal on from the state it was read in: its
// decision, result and error are written only if it is still in that state.
// Otherwise someone decided it first, and the answer is ErrStale.
func (s *Store) DecideProposal(ctx context.Context, p core.Proposal, from string) error {
	result, err := s.sealResult(p.Result)
	if err != nil {
		return err
	}
	res, err := s.q(ctx).ExecContext(ctx, `UPDATE proposals SET state = ?, decided_by = ?, decided_at = ?,
		decision_note = ?, result = ?, error = ?, updated_at = ? WHERE id = ? AND state = ?`,
		p.State, actorText(p.DecidedBy), unixPtr(p.DecidedAt), p.DecisionNote, result, p.Error, unix(p.UpdatedAt),
		p.ID, from)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		if err == nil {
			err = ErrStale
		}
		return err
	}
	return nil
}

// sealResult seals what a carried-out proposal answered: it is shown to
// readers masked, and kept like its input.
func (s *Store) sealResult(result json.RawMessage) ([]byte, error) {
	if result == nil {
		return []byte{}, nil
	}
	return s.keys.SealJSON(result)
}

func (s *Store) openResult(sealed []byte) json.RawMessage {
	if len(sealed) == 0 {
		return nil
	}
	var result json.RawMessage
	if err := s.keys.OpenJSON(sealed, &result); err == nil {
		return result
	}
	if json.Valid(sealed) { // written in the clear by a build before sealing
		return json.RawMessage(sealed)
	}
	return nil
}

// Proposal loads one proposal.
func (s *Store) Proposal(ctx context.Context, id string) (core.Proposal, error) {
	return s.scanProposal(s.q(ctx).QueryRowContext(ctx, "SELECT "+proposalColumns+" FROM proposals WHERE id = ?", id))
}

// ProposalFilter narrows a listing.
type ProposalFilter struct {
	State   string // pending, … or empty for every state
	AgentID string
	// Before pages backwards: proposals made before this moment.
	Before time.Time
	Limit  int
}

// Proposals lists proposals, newest first.
func (s *Store) Proposals(ctx context.Context, f ProposalFilter) ([]core.Proposal, error) {
	var where []string
	var args []any
	if f.State != "" {
		where = append(where, "state = ?")
		args = append(args, f.State)
	}
	if f.AgentID != "" {
		where = append(where, "agent_id = ?")
		args = append(args, f.AgentID)
	}
	if !f.Before.IsZero() {
		where = append(where, "created_at < ?")
		args = append(args, unix(f.Before))
	}
	tail := ""
	if len(where) > 0 {
		tail = "WHERE " + strings.Join(where, " AND ") + " "
	}
	limit := f.Limit
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := s.q(ctx).QueryContext(ctx,
		"SELECT "+proposalColumns+" FROM proposals "+tail+"ORDER BY created_at DESC, id DESC LIMIT ?", append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []core.Proposal{}
	for rows.Next() {
		p, err := s.scanProposal(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// ---------- idempotency ----------

// Replay is what a request with an idempotency key answered the first time.
type Replay struct {
	Op       string
	Status   int
	Response json.RawMessage
}

// Idempotent looks up the answer an actor's request with this key was given,
// if it was given one within the day.
func (s *Store) Idempotent(ctx context.Context, actorID, key string, now time.Time) (Replay, bool, error) {
	var (
		r      Replay
		sealed []byte
	)
	err := s.q(ctx).QueryRowContext(ctx, `SELECT op, status, response FROM idempotency
		WHERE actor_id = ? AND key = ? AND created_at >= ?`, actorID, key, unix(now.Add(-24*time.Hour))).
		Scan(&r.Op, &r.Status, &sealed)
	if errors.Is(err, sql.ErrNoRows) {
		return r, false, nil
	}
	if err != nil {
		return r, false, err
	}
	if err := s.keys.OpenJSON(sealed, &r.Response); err != nil {
		return r, false, nil // sealed under another key: answer afresh
	}
	return r, true, nil
}

// RememberIdempotent keeps the answer to a request with an idempotency key.
func (s *Store) RememberIdempotent(ctx context.Context, actorID, key string, r Replay, now time.Time) error {
	sealed, err := s.keys.SealJSON(r.Response)
	if err != nil {
		return err
	}
	_, err = s.q(ctx).ExecContext(ctx, `INSERT INTO idempotency (actor_id, key, op, status, response, created_at)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (actor_id, key) DO UPDATE SET op = excluded.op, status = excluded.status,
			response = excluded.response, created_at = excluded.created_at`,
		actorID, key, r.Op, r.Status, sealed, unix(now))
	return err
}
