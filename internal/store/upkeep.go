package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/itswl/quotapulse/internal/provider"
)

// ---------- custom provider definitions ----------

// CustomProviders lists the definitions saved from the dashboard.
func (s *Store) CustomProviders(ctx context.Context) ([]provider.Definition, error) {
	rows, err := s.q(ctx).QueryContext(ctx, "SELECT definition FROM providers ORDER BY id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	defs := []provider.Definition{}
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var def provider.Definition
		if err := json.Unmarshal([]byte(raw), &def); err != nil {
			continue // a damaged row must not take the whole catalog down
		}
		def.Builtin = false
		defs = append(defs, def)
	}
	return defs, rows.Err()
}

// CustomProvider loads one saved definition.
func (s *Store) CustomProvider(ctx context.Context, id string) (provider.Definition, error) {
	var raw string
	err := s.q(ctx).QueryRowContext(ctx, "SELECT definition FROM providers WHERE id = ?", id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return provider.Definition{}, ErrNotFound
	}
	if err != nil {
		return provider.Definition{}, err
	}
	var def provider.Definition
	if err := json.Unmarshal([]byte(raw), &def); err != nil {
		return def, fmt.Errorf("stored definition %s is not valid JSON: %w", id, err)
	}
	def.Builtin = false
	return def, nil
}

// SaveProvider inserts or replaces a saved definition.
func (s *Store) SaveProvider(ctx context.Context, def provider.Definition, now time.Time) error {
	def.Builtin, def.Checked = false, ""
	_, err := s.q(ctx).ExecContext(ctx, `INSERT INTO providers (id, definition, created_at, updated_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET definition = excluded.definition, updated_at = excluded.updated_at`,
		def.ID, mustJSON(def), unix(now), unix(now))
	return err
}

// DeleteProvider removes a saved definition.
func (s *Store) DeleteProvider(ctx context.Context, id string) error {
	return affected(s.q(ctx).ExecContext(ctx, "DELETE FROM providers WHERE id = ?", id))
}

// ProviderInUse counts the accounts that use a definition.
func (s *Store) ProviderInUse(ctx context.Context, id string) (int, error) {
	var n int
	err := s.q(ctx).QueryRowContext(ctx, "SELECT COUNT(*) FROM accounts WHERE provider = ?", id).Scan(&n)
	return n, err
}

// ---------- upkeep ----------

// Prune deletes readings and closed incidents older than the cutoff, and
// finished deliveries with them. It returns how many readings went.
//
// The newest reading of every meter is kept whatever its age: it is the
// meter's current value, and a meter that has not moved in two years still
// has one.
func (s *Store) Prune(ctx context.Context, cutoff time.Time) (int64, error) {
	var removed int64
	err := s.tx(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `DELETE FROM readings WHERE ts < ?1
			AND ts < (SELECT MAX(ts) FROM readings AS newest WHERE newest.meter_id = readings.meter_id)`, unix(cutoff))
		if err != nil {
			return err
		}
		removed, _ = result.RowsAffected()
		if _, err := tx.ExecContext(ctx,
			"DELETE FROM incidents WHERE state = 'resolved' AND resolved_at < ?", unix(cutoff)); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			"DELETE FROM deliveries WHERE status != 'pending' AND created_at < ?", unix(cutoff)); err != nil {
			return err
		}
		// The log goes with what it tells of. Its IDs are never reused, so
		// an agent whose cursor points into what was pruned reads on from
		// the oldest entry left.
		if _, err := tx.ExecContext(ctx, "DELETE FROM events WHERE at < ?", unix(cutoff)); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			"DELETE FROM proposals WHERE state != 'pending' AND updated_at < ?", unix(cutoff)); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "DELETE FROM idempotency WHERE created_at < ?", unix(cutoff))
		return err
	})
	return removed, err
}

// Backup writes a consistent copy of the database to path. VACUUM INTO
// takes a snapshot without stopping writers, and the copy comes out compact.
func (s *Store) Backup(ctx context.Context, path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	_, err := s.db.ExecContext(ctx, "VACUUM INTO ?", path)
	return err
}

// Stats describes the size of the database.
type Stats struct {
	Bytes      int64 `json:"bytes"`
	Accounts   int   `json:"accounts"`
	Meters     int   `json:"meters"`
	Readings   int   `json:"readings"`
	Reminders  int   `json:"reminders"`
	Incidents  int   `json:"incidents"`
	Deliveries int   `json:"deliveries"`
	Events     int   `json:"events"`
	Agents     int   `json:"agents"`
}

// Stats counts what is stored.
func (s *Store) Stats(ctx context.Context) (Stats, error) {
	var st Stats
	err := s.q(ctx).QueryRowContext(ctx, `SELECT
		(SELECT COUNT(*) FROM accounts), (SELECT COUNT(*) FROM meters), (SELECT COUNT(*) FROM readings),
		(SELECT COUNT(*) FROM reminders), (SELECT COUNT(*) FROM incidents), (SELECT COUNT(*) FROM deliveries),
		(SELECT COUNT(*) FROM events), (SELECT COUNT(*) FROM agents),
		(SELECT page_count * page_size FROM pragma_page_count(), pragma_page_size())`).
		Scan(&st.Accounts, &st.Meters, &st.Readings, &st.Reminders, &st.Incidents, &st.Deliveries,
			&st.Events, &st.Agents, &st.Bytes)
	return st, err
}

// Empty reports whether nothing has been configured yet: no accounts, no
// reminders, no channels. A fresh database is offered the bootstrap bundle.
func (s *Store) Empty(ctx context.Context) (bool, error) {
	var n int
	err := s.q(ctx).QueryRowContext(ctx, `SELECT
		(SELECT COUNT(*) FROM accounts) + (SELECT COUNT(*) FROM reminders) + (SELECT COUNT(*) FROM channels)
		+ (SELECT COUNT(*) FROM meters) + (SELECT COUNT(*) FROM agents)`).Scan(&n)
	return n == 0, err
}
