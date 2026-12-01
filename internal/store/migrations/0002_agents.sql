-- QuotaPulse schema, version 2: agents work here next to the person.
--
-- An agent is an identity with a key of its own and grants: scopes it uses
-- directly, and scopes it may use only by proposal. Whatever anyone does is
-- written to one log, which is the dashboard's history and an agent's feed.
-- Incidents have an owner and a timeline, and can be handed from one to the
-- other. Times are Unix seconds, as everywhere.

-- A 1.x API token becomes an agent of its own and keeps its key. One that
-- may only report readings is a script, not an agent: an integration.
ALTER TABLE tokens RENAME TO agents;
ALTER TABLE agents RENAME COLUMN last_used_at TO last_seen_at;
ALTER TABLE agents ADD COLUMN kind TEXT NOT NULL DEFAULT 'agent';
ALTER TABLE agents ADD COLUMN description TEXT NOT NULL DEFAULT '';
ALTER TABLE agents ADD COLUMN propose TEXT NOT NULL DEFAULT '[]';  -- scopes it may use by proposal only
ALTER TABLE agents ADD COLUMN enabled INTEGER NOT NULL DEFAULT 1;
ALTER TABLE agents ADD COLUMN cursor INTEGER NOT NULL DEFAULT 0;   -- the last event its feed showed it
ALTER TABLE agents ADD COLUMN updated_at INTEGER NOT NULL DEFAULT 0;
UPDATE agents SET
    id = CASE WHEN id LIKE 'tok\_%' ESCAPE '\' THEN 'agt_' || substr(id, 5) ELSE id END,
    kind = CASE WHEN scopes = '["ingest"]' THEN 'integration' ELSE 'agent' END,
    updated_at = created_at;

-- Who owns an incident, and who acknowledged it: an actor as JSON
-- ({"kind","id","name"}), or '' for nobody.
ALTER TABLE incidents ADD COLUMN assignee TEXT NOT NULL DEFAULT '';
ALTER TABLE incidents ADD COLUMN assigned_at INTEGER;
ALTER TABLE incidents ADD COLUMN acked_by TEXT NOT NULL DEFAULT '';

-- A channel an agent reads instead of people: how that agent is woken.
ALTER TABLE channels ADD COLUMN agent_id TEXT NOT NULL DEFAULT '';

-- The agent a message to people was held back for, while it had the first go.
ALTER TABLE deliveries ADD COLUMN held_for TEXT NOT NULL DEFAULT '';

-- The log. AUTOINCREMENT: an ID is never reused, even after old entries are
-- pruned, because it is the cursor agents read the log by.
CREATE TABLE events (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    at           INTEGER NOT NULL,
    type         TEXT NOT NULL,
    actor_kind   TEXT NOT NULL,
    actor_id     TEXT NOT NULL,
    actor_name   TEXT NOT NULL,
    via          TEXT NOT NULL DEFAULT '',
    subject_type TEXT NOT NULL DEFAULT '',
    subject_id   TEXT NOT NULL DEFAULT '',
    subject_name TEXT NOT NULL DEFAULT '',
    incident_id  TEXT NOT NULL DEFAULT '',
    note         TEXT NOT NULL DEFAULT '',
    data         TEXT NOT NULL DEFAULT '{}'
);

CREATE INDEX events_incident ON events (incident_id, id) WHERE incident_id <> '';
CREATE INDEX events_subject ON events (subject_type, subject_id, id);
CREATE INDEX events_actor ON events (actor_kind, actor_id, id);
CREATE INDEX events_at ON events (at);

-- The history so far, so that the log does not start empty: every incident
-- opened, and every one resolved, in the order it happened.
INSERT INTO events (at, type, actor_kind, actor_id, actor_name, via, subject_type, subject_id, subject_name, incident_id, data)
SELECT at, type, 'system', 'quotapulse', 'QuotaPulse', 'system', subject_type, subject_id, title, id, data FROM (
    SELECT opened_at AS at, 'incident.opened' AS type, 0 AS ord, subject_type, subject_id, title, id,
           json_object('kind', kind, 'reason', reason, 'severity', severity, 'facts', json(data)) AS data
    FROM incidents
    UNION ALL
    SELECT resolved_at, 'incident.resolved', 1, subject_type, subject_id, title, id,
           json_object('kind', kind, 'reason', reason, 'severity', severity, 'facts', json(data))
    FROM incidents WHERE resolved_at IS NOT NULL
) ORDER BY at, ord, id;

-- An agent that was already here starts its feed at the present.
UPDATE agents SET cursor = COALESCE((SELECT MAX(id) FROM events), 0);

-- Changes an agent asked for, waiting for the person or decided by them.
CREATE TABLE proposals (
    id            TEXT PRIMARY KEY,
    op            TEXT NOT NULL,
    input         BLOB NOT NULL,             -- sealed JSON: it may carry a credential
    reason        TEXT NOT NULL DEFAULT '',
    agent_id      TEXT NOT NULL,
    agent_name    TEXT NOT NULL,
    subject_type  TEXT NOT NULL DEFAULT '',
    subject_id    TEXT NOT NULL DEFAULT '',
    subject_name  TEXT NOT NULL DEFAULT '',
    preview       TEXT NOT NULL DEFAULT '{}', -- what it would do, rehearsed when proposed
    state         TEXT NOT NULL,
    decided_by    TEXT NOT NULL DEFAULT '',  -- an actor as JSON
    decided_at    INTEGER,
    decision_note TEXT NOT NULL DEFAULT '',
    result        TEXT NOT NULL DEFAULT '',  -- what the operation answered, as JSON
    error         TEXT NOT NULL DEFAULT '',
    created_at    INTEGER NOT NULL,
    updated_at    INTEGER NOT NULL,
    expires_at    INTEGER NOT NULL
) WITHOUT ROWID;

CREATE INDEX proposals_state ON proposals (state, created_at);
CREATE INDEX proposals_agent ON proposals (agent_id, created_at);

-- A retried request answers what the first one did, once. The answer may
-- hold a new key, so it is sealed.
CREATE TABLE idempotency (
    actor_id   TEXT NOT NULL,
    key        TEXT NOT NULL,
    op         TEXT NOT NULL,
    status     INTEGER NOT NULL,
    response   BLOB NOT NULL,
    created_at INTEGER NOT NULL,
    PRIMARY KEY (actor_id, key)
) WITHOUT ROWID;
