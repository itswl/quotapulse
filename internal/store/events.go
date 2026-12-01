package store

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/itswl/quotapulse/internal/core"
)

const eventColumns = `id, at, type, actor_kind, actor_id, actor_name, via, subject_type, subject_id, subject_name,
	incident_id, note, data`

func scanEvent(row interface{ Scan(...any) error }) (core.Event, error) {
	var (
		e    core.Event
		at   int64
		data string
	)
	err := row.Scan(&e.ID, &at, &e.Type, &e.Actor.Kind, &e.Actor.ID, &e.Actor.Name, &e.Actor.Via,
		&e.SubjectType, &e.SubjectID, &e.SubjectName, &e.IncidentID, &e.Note, &data)
	if err != nil {
		return e, err
	}
	e.At = timeOf(at)
	e.Data = map[string]any{}
	_ = json.Unmarshal([]byte(data), &e.Data)
	return e, nil
}

// AddEvent appends an entry to the log and sets its ID and time. In an
// operation's transaction it is part of the operation: a change that is
// rolled back leaves no entry behind.
func (s *Store) AddEvent(ctx context.Context, e *core.Event, now time.Time) error {
	if e.At.IsZero() {
		e.At = now
	}
	e.At = e.At.UTC().Truncate(time.Second)
	if e.Data == nil {
		e.Data = map[string]any{}
	}
	result, err := s.q(ctx).ExecContext(ctx, `INSERT INTO events
		(at, type, actor_kind, actor_id, actor_name, via, subject_type, subject_id, subject_name, incident_id, note, data)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		unix(e.At), e.Type, e.Actor.Kind, e.Actor.ID, e.Actor.Name, e.Actor.Via,
		e.SubjectType, e.SubjectID, e.SubjectName, e.IncidentID, e.Note, mustJSON(e.Data))
	if err != nil {
		return err
	}
	e.ID, err = result.LastInsertId()
	return err
}

// EventFilter narrows a reading of the log.
type EventFilter struct {
	// Forward reads on from a cursor, After: entries with a greater ID,
	// oldest first. Otherwise the log is read backwards, newest first —
	// except an incident's timeline, which reads as it happened.
	Forward bool
	After   int64
	// Before pages backwards: entries with a smaller ID.
	Before int64
	// UpTo leaves out what came after: entries with a greater ID.
	UpTo int64
	// Types keeps entries of these types, or of a family when one ends in
	// ".": "incident." is every incident entry.
	Types       []string
	IncidentID  string
	SubjectType string
	SubjectID   string
	ActorKind   string
	ActorID     string
	Limit       int
}

// Events reads the log.
func (s *Store) Events(ctx context.Context, f EventFilter) ([]core.Event, error) {
	var where []string
	var args []any
	if f.Forward {
		where = append(where, "id > ?")
		args = append(args, f.After)
	}
	if f.Before > 0 {
		where = append(where, "id < ?")
		args = append(args, f.Before)
	}
	if f.UpTo > 0 {
		where = append(where, "id <= ?")
		args = append(args, f.UpTo)
	}
	if len(f.Types) > 0 {
		var any []string
		for _, t := range f.Types {
			if strings.HasSuffix(t, ".") {
				any = append(any, "type LIKE ? ESCAPE '\\'")
				args = append(args, strings.ReplaceAll(t, "_", "\\_")+"%")
			} else {
				any = append(any, "type = ?")
				args = append(args, t)
			}
		}
		where = append(where, "("+strings.Join(any, " OR ")+")")
	}
	for column, value := range map[string]string{
		"incident_id": f.IncidentID, "subject_type": f.SubjectType, "subject_id": f.SubjectID,
		"actor_kind": f.ActorKind, "actor_id": f.ActorID,
	} {
		if value != "" {
			where = append(where, column+" = ?")
			args = append(args, value)
		}
	}
	tail := ""
	if len(where) > 0 {
		tail = "WHERE " + strings.Join(where, " AND ") + " "
	}
	order := "ORDER BY id DESC "
	if f.Forward || (f.Before == 0 && f.IncidentID != "") {
		order = "ORDER BY id "
	}
	limit := f.Limit
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := s.q(ctx).QueryContext(ctx, "SELECT "+eventColumns+" FROM events "+tail+order+"LIMIT ?",
		append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	events := []core.Event{}
	for rows.Next() {
		e, err := scanEvent(rows)
		if err != nil {
			return nil, err
		}
		events = append(events, e)
	}
	return events, rows.Err()
}

// LastEventID is the newest entry's ID: the present, as a cursor.
func (s *Store) LastEventID(ctx context.Context) (int64, error) {
	var id int64
	err := s.q(ctx).QueryRowContext(ctx, "SELECT COALESCE(MAX(id), 0) FROM events").Scan(&id)
	return id, err
}

// Tally is how many entries one actor made of one type.
type Tally struct {
	Actor core.Actor
	Type  string
	Count int
}

// TallyEvents counts the entries made since a moment by actors of a kind, by
// actor and type: what each agent did over a stretch, for the digest.
func (s *Store) TallyEvents(ctx context.Context, actorKind string, since time.Time) ([]Tally, error) {
	// The name is the one the actor had on its latest entry of the type.
	rows, err := s.q(ctx).QueryContext(ctx, `SELECT actor_id, actor_name, type, COUNT(*), MAX(id) FROM events
		WHERE actor_kind = ? AND at >= ? GROUP BY actor_id, type ORDER BY actor_id, type`,
		actorKind, unix(since.UTC()))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	tallies := []Tally{}
	for rows.Next() {
		var (
			t    Tally
			last int64
		)
		if err := rows.Scan(&t.Actor.ID, &t.Actor.Name, &t.Type, &t.Count, &last); err != nil {
			return nil, err
		}
		t.Actor.Kind = actorKind
		tallies = append(tallies, t)
	}
	return tallies, rows.Err()
}
