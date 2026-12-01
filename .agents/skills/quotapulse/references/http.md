# Over HTTP, for agents without the MCP tools

Every MCP tool is an operation, and every operation answers over HTTP at the
same name, with the same input as its JSON body:

```bash
qp() { curl -sS -H "Authorization: Bearer $QUOTAPULSE_TOKEN" -H "Content-Type: application/json" "$@"; }
op() { qp -X POST "$QUOTAPULSE_URL/api/v1/ops/$1" -d "${2:-{\}}"; }

op whoami
op attention
op list_meters '{"query": "deepseek"}'
op acknowledge '{"incident": "inc_…", "reason": "topped up through the billing API"}'
op update_meter '{"meter": "OpenRouter", "rules": {"low": 5}, "dry_run": true}'
```

The `quotapulse` binary does the same, with the same two variables set:

```bash
quotapulse ops                                   # what this key may call
quotapulse ops update_meter                      # one operation: what it does, its input schema
quotapulse call list_dates '{"query": "rent"}'   # the input may also come on stdin
```

How it behaves:

- **The catalog.** `GET /api/v1/ops` lists the operations this key may call,
  each with its input schema, the scope it needs, whether it changes anything,
  whether it can be rehearsed, and the `grant`: `direct`, or `proposal` for one
  you may only ask for. `?all=1` lists everything, with what is out of reach.
- **Answers** are the operation's own answer, as it is: pipe a read straight
  into `jq`. The header `X-QuotaPulse-Outcome` says what happened: `done`;
  `rehearsed` for a `dry_run`; `proposed` — status 202 — when the change waits
  for the person.
- **Errors** come as `{"error": {"code", "message", "hint", "scope", "matches"}}`
  with an HTTP status: `invalid` 400, `forbidden` 403, `not_found` and
  `unknown_operation` 404, `conflict` and `ambiguous` 409.
- **Retries.** Send `Idempotency-Key: <anything unique>` with a change: a retry
  with the same key within a day gets the first answer, and the change is made
  once.
- **Language.** `?lang=zh` or `?lang=en`, or the header `X-QuotaPulse-Lang`,
  picks the language of headlines, summaries and the log. Without it, the
  person's own language is used.
- **Unknown fields are refused.** A misspelt field is a 400, not a setting that
  is silently ignored.

## Waiting for work

```bash
while true; do
  op changes '{"wait": 50}' | jq -c '.events[] | {type, by, summary, note}'
done
```

Without `after`, `changes` reads on from where this agent's last call left off.

## The dashboard's routes

The dashboard uses REST routes of its own (`/api/v1/meters`, `/api/v1/reminders`,
…), described in the repository's `docs/API.md`. They carry out the same
operations, under the same names, and work with a key too — but they answer in
the dashboard's shapes, and a change you may only propose is refused there
with a hint to use the operation instead. Prefer `/api/v1/ops`.

Two of them have no operation:

| Request | Scope | Does |
| --- | --- | --- |
| `GET /api/v1/push` | `admin` | `{public_key}` — what a browser subscribes with |
| `POST /api/v1/push/subscriptions` | `admin` | Turns a browser's push subscription into a channel |

Both are a browser's business: nobody else has a subscription to hand over.

## Report a reading from a script

A script that reports on a schedule usually posts to the ingest route, which
takes a reading as it is:

```bash
qp -X POST "$QUOTAPULSE_URL/api/v1/ingest" \
  -d '{"meter": "claude-code", "name": "Claude Code", "kind": "counter", "unit": "USD", "value": 61.75}'
```

Send one reading as an object, or up to 500 as `{"readings": [...]}` — or call
`record_reading` / `record_readings` as operations.

| Field | |
| --- | --- |
| `meter` | Required. The key |
| `value` | Required |
| `kind` | Required the first time a key is seen |
| `name`, `unit` | Optional |
| `limit`, `resets_at`, `window_seconds` | For a quota |
| `at` | When the value was read. Optional; it may be in the past, never in the future |

A script that reports regularly runs from cron with the same two variables,
under an integration's key: one that may only report. The repository's
`scripts/claude-code-usage.py` is a complete example: it reports what Claude
Code has cost this month as a counter.
