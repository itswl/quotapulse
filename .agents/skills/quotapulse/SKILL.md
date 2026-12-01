---
name: quotapulse
description: >-
  Work the user's QuotaPulse server beside them: what is running out, what is
  due and what has been spent; the problems that are yours to handle — take
  them, deal with them, note what you did, or hand them to the person with a
  note; and changes to make or to propose. QuotaPulse is a self-hosted watcher
  of API balances, plan quotas, spend and dates such as renewals and
  birthdays. Use it when the user asks how much is left on an API account or
  plan, how long a balance will last, what this month cost, or what is coming
  up; when they want a renewal or birthday remembered; before a long or costly
  job on a metered API, to check that the account can take it; and when you
  are its agent, to work through your inbox. Chinese requests count too:
  余额还能用几天, 额度还剩多少, 这个月花了多少, 提醒我续费/生日, 农历生日,
  处理告警, 有什么要我处理的.
  It works through a connected QuotaPulse MCP server, or over HTTP with
  QUOTAPULSE_URL and QUOTAPULSE_TOKEN.
---

# QuotaPulse

QuotaPulse watches two kinds of things for one person:

- **Meters** are things that run out. There are three kinds:
  - `balance`: a prepaid balance.
  - `quota`: an allowance that resets, often given in `%`.
  - `counter`: a running total of spend.

  Most are read from a platform every half hour through an **account**, and a
  script can push others in.
- **Dates** are things that come due, such as renewals, birthdays, anniversaries
  and expiries. They can be on the solar or the lunar calendar.

Anything wrong, or a date that is near, becomes an **incident** — a problem.
Incidents are the only thing the person is ever notified about.

You work beside the person. Every change you make is written to a log they
read, with your name and your reason. A problem can be yours, theirs or
nobody's, and you can hand one to them. Some changes you may only ask for:
they wait for the person to approve.

## Connect

1. **MCP.** If the tools `whoami`, `attention` and the rest are available, use
   them. The server is usually named `quotapulse`. It offers only what your
   key allows, directly or by proposal.
2. **HTTP.** If there are no tools but `QUOTAPULSE_URL` and `QUOTAPULSE_TOKEN`
   are set, call the same operations over HTTP: `POST
   $QUOTAPULSE_URL/api/v1/ops/{name}` with the tool's input as the JSON body.
   See [references/http.md](references/http.md). The `quotapulse` binary does the
   same from a shell: `quotapulse call whoami`.
3. **Neither.** Tell the user how to connect:
   1. In the dashboard, under **Settings → Agents**, add an agent. For each
      kind of thing, choose whether it may do it, may only ask first, or not:

      | Scope | Lets the agent |
      | --- | --- |
      | `read` | Ask anything: what needs attention, meters and headroom, dates, spend, problems and their timelines, the log, accounts, settings, providers |
      | `act` | Take, acknowledge, note and hand over problems; add, change, snooze and complete dates; mute meters; ask for a fresh reading |
      | `ingest` | Report readings |
      | `admin` | Everything the dashboard can do: accounts, meters' rules, channels, agents, settings, export and backup |

   2. The key is shown once, with an MCP configuration to paste:

      ```json
      {"mcpServers": {"quotapulse": {"type": "http", "url": "https://<their server>/mcp",
        "headers": {"Authorization": "Bearer qp_…"}}}}
      ```

      Or export the two variables instead.

A key is a credential. Never print it, repeat it back, or write it into a file
that is committed anywhere.

## Start: who you are here

Call `whoami` once. It says:

- `grants.direct`: what you may do. `grants.by_proposal`: what you may only ask
  for — calling such a tool makes a proposal instead of the change.
- `responder`: whether you **answer first**. If so, new problems are assigned to
  you and the person's channels wait `hold_minutes` for you.
- `open_work`: how many problems are yours. `language`: the person's language —
  speak it to them.

Then `inbox` for what is yours, or `attention` for the state of things.

## What needs attention

`attention` returns:

- `status`: the worst open problem, `ok`, `warning` or `critical`.
- `open`: each open problem, with a `headline` written for a person, and its
  `assignee` when someone has it. Quote or paraphrase the headline rather than
  recomputing it.
- `upcoming`: dates inside the look-ahead window. `days: 0` means today.
- `notifications_muted`: true while notifications are recorded but not sent.

`inbox` is what is yours: `assigned` problems, oldest first; as the first
responder, `unassigned` ones you may take; and your `proposals`, waiting or
decided this week. It ends with `next`, what to do now.

When the question is why nobody was told, the answer is in `list_deliveries`,
and in a problem's timeline (`get_incident`): whether the message went, was
held for the agent answering first, or what the channel said when it failed.

For detail, use `list_meters`, then `get_meter` for one meter (its rules, open
problems and spend per day). `list_meters` matches `query` against any part of
a meter's name, account or provider. `get_meter` needs the meter's `id`, or its
whole `name` as `list_meters` gave it (case does not matter). An account with
several meters names each one "account · meter".

The tools answer in English unless the endpoint asks for Chinese (`?lang=zh`
on the MCP URL). Speak the person's language when you relay an answer.

### Read a meter honestly

- **Units.** An amount is in its meter's own `unit`: a currency code, `%`, or a
  label such as `calls`.
  - Never add amounts that are in different units.
  - A quota is not money. Never add it to spend.
  - For a total across currencies, use `get_spend`. It converts with the user's
    own rates and lists in `unconverted` any currency it left out. Say so when
    that list is not empty.
- **Runway.** `runway_days` is a forecast from the recent pace, as of
  `sampled_at`, not as of now.
  - Say "about 12 days at the recent pace", not "12 days left".
  - When `forecast_confidence` is `none` or `low`, say the history is still thin.
  - When `runway_days` is absent, nothing is being spent. It does not mean
    "lasts forever".
- **Freshness.** Look at how old `sampled_at` is.
  - `status: failing`: the account cannot be read right now. The value is the
    last one seen; present it as such.
  - `sample_now` (needs `act`) asks for a fresh reading. It arrives within
    seconds; call `list_meters` again to see it.
- **Quota.** Read `remaining_pct` and `resets_at`. `exhausts_at` appears only when
  the quota will run out before it resets at the current pace.
- **Counter.** `value` is the total so far, usually for the current period.
  `month_spend` is what was spent this calendar month. A counter cannot run out,
  so its `headroom` is always `unknown`. What can go wrong is going over a monthly
  budget (`rules.budget` in `get_meter`), and that shows up as a `budget`
  problem.
- **Time.** Times are RFC 3339 in UTC. Dates are `YYYY-MM-DD` in the user's time
  zone, which every result gives in `timezone`. Tell the user times in that zone.

## Before a long or costly job

Before running something that will spend a metered API or plan, check the
account first. That means a batch of model calls, a long agent run on a coding
plan, or a large crawl through a paid API. Call `list_meters` with `query` set to
the platform or account name, and read `headroom`:

| `headroom` | What to do |
| --- | --- |
| `ok` | Go ahead |
| `low` | Before starting, tell the user what is left and when it runs out or resets. If another account says `ok` and the job could use either, prefer it |
| `exhausted` | Do not start on this account. Say so |
| `unknown` | It is not known to be fine. The account cannot be read, has never been read, or this is a counter. Say which. `sample_now` may settle it |

A quota with `exhausts_at` set is already on course to run out before it resets,
and a large job brings that closer.

An account that has never been read has no meters, so the query finds nothing.
Before concluding the account is not watched, look in `attention` for a
`failing` problem about it. Its headline names the account and the detail says
why it cannot be read.

## Work a problem

When a problem is yours — in your inbox, or because you took it:

1. **Look.** `get_incident` gives its headline, its timeline (who took it, what
   was noted, what was sent and to whom), the meter or date it is about, and
   `can`: the operations you may use on it now.
2. **Find out.** `get_meter` for spend per day and top-ups, `sample_now` for a
   fresh reading, `list_deliveries` for what was sent. Use your own tools too —
   a platform's billing page, the user's logs — whatever you have.
3. **Act** if you can: the right fix is usually outside QuotaPulse (a top-up, a
   new key, pausing a runaway job). Inside it: `snooze_date`, `complete_date`,
   `mute_meter`, a rule change (often a proposal).
4. **Close the loop:**
   - Dealt with, or being dealt with? `acknowledge` it, with a `reason` saying
     what was done. It stays open until its cause is gone, and stops repeating.
     Never acknowledge to tidy a list: the person reads your reason.
   - Found something the next one should know? `note_incident`.
   - Cannot, or should not, finish it alone — a payment, a decision, a key only
     the person can make? `hand_over`, with a `note` that says what you found,
     what you tried and what they must do. They are told at once, your note
     first.
   - `take_incident` makes a problem yours; `assign_incident` gives one to the
     person, another agent, or nobody.

**As the first responder** you get new operational problems first, and the
person's messages wait `hold_minutes` for you. If you acknowledge in time,
nobody is woken: the person reads what you did in the log. If you hand it over,
they hear now, with your note. If you do nothing, they hear when the wait is
over. Critical problems reach the person at once anyway — still work them.
Date reminders are the person's own; you do not answer for them.

**Waiting for work.** Do not poll in a tight loop. `changes` with `wait` (up to
50 seconds) sleeps until something happens and answers what did: problems
opening, escalating and resolving, what others did, decisions on your
proposals. Without `after` it reads on from where your last call left off, so
you never see an entry twice. With `types` it passes over the rest, and your
place moves past them too: for a look at some types, use `list_activity`. A channel that wakes you — a webhook of yours,
set up by the person — is told at once when a problem opens or is given to you.

## Change things

Do what the user asks, or what your work needs. Repeat back what was done.
Where a request is ambiguous, check first. A tool that takes a meter, an
account, a date, a channel or an agent accepts its `id`, or its name when
exactly one has that name.

Every change takes:

- `reason`: why, in a sentence. It is written to the log with your name; the
  person reads it. Always give one.
- `dry_run: true` (where offered): rehearse. The change runs for real, is
  undone, and you get what it would change field by field, and the problems it
  would open or resolve. Use it before any change whose effect you are unsure
  of — new rules on a meter above all.

**Proposals.** A tool you may only propose says so in its description. Calling
it does not make the change: it makes a proposal, rehearsed, that waits for the
person in the dashboard and in their notifications, and answers
`"proposed": true`. Its outcome — `proposal.approved`, `proposal.rejected` with
their note, or `proposal.failed` with why — arrives in `changes` and in your
`inbox`. Approved, it is carried out as your change. When you may make a change
but think the person should decide, use `propose` with the operation's name and
input. `withdraw_proposal` takes one back. Never ask again for what was
rejected without something new to say.

### With `act`

- **Dates.** The rules are in [references/dates.md](references/dates.md).
  1. Search first with `list_dates` and a `query`. A date with the same title and
     rule as one that exists is refused as a duplicate.
  2. Unsure where a rule lands? `preview_date` (needs only `read`) takes the same
     fields as `add_date` and answers without saving anything.
  3. `add_date`. After adding, read back where it landed: `next`, `days` and
     `lunar` for a lunar date. Make sure that is the day the user meant.
  4. `update_date` changes what it is told to and leaves the rest: send only
     what should change. Its `rule` is a date's `schedule` field from
     `list_dates`, edited. `enabled: false` switches a date off without losing
     it. If one lands wrong, change it; never add a second copy.
  5. `delete_date` removes a date for good. Prefer `update_date` with
     `enabled: false` unless the user asks for it to be gone.
- **`complete_date`** marks the upcoming occurrence as dealt with: paid, renewed,
  celebrated. Its reminders stop and the date moves on to the next occurrence.
  Use it only for an occurrence that has actually been dealt with.
  **`reopen_date`** takes the mark back.
- **`snooze_date`** holds a date's reminders until a day (`until`, `YYYY-MM-DD`);
  the date still shows as upcoming. **`unsnooze_date`** wakes it.
- **`mute_meter`** holds back a meter's notifications until a moment (`until`,
  RFC 3339); **`unmute_meter`** lifts it.
- **`sample_now`** reads one account, or every account, now.

### With `ingest`

- **`record_reading`** reports a value QuotaPulse cannot read by itself, and
  **`record_readings`** reports up to 500 at once.
  - The key is lowercase letters, digits, `.`, `-` and `_`.
  - The first reading for a key must give its `kind`.
  - A counter takes the running total so far, never the increase since last
    time. A drop in a counter means it started over.
  - A quota may give `limit`, `resets_at` and `window_seconds`; a reading may
    give `at` when it was taken earlier.
  - Sending the same reading twice changes nothing.
  - For a value that should be reported regularly, write a script that posts to
    `/api/v1/ingest` from cron (see [references/http.md](references/http.md)),
    rather than reporting it by hand once.

### With `admin`, or by proposal

Everything else the dashboard can do. Each of these carries a secret, changes
what everyone is told, or can lock somebody out: do one only when it was asked
for, or propose it and let the person decide.

- **Accounts.** `list_accounts` (needs only `read`) shows them with the
  credential masked. `test_account` tries a credential without saving it: use
  it before `add_account`. `update_account` edits one; a secret left out keeps
  its stored value, and `enabled: false` stops the reading without losing
  anything. `delete_account` removes it with its meters and their history.
- **Meters.** `update_meter` renames a meter, hides it (`hidden`), sorts it,
  corrects the unit of a meter reported from outside, or replaces its `rules` as
  a whole (a rule left out goes back to the default; `0` turns one off).
  Rehearse rules with `dry_run` first. `delete_meter` removes a meter and its
  history.
- **Notifications.** `list_deliveries` (needs only `read`) is the log of what
  was sent and what failed. `retry_delivery` queues a failed message again;
  `send_digest` sends the digest now. Channels: `list_channel_types` (needs
  only `read`), `list_channels`, `add_channel`, `update_channel`,
  `delete_channel` and `test_channel`, which sends a test message and answers
  with the platform's refusal when it has one. A channel with `agent` set wakes
  that agent instead of telling people.
- **Agents.** `list_agents` (needs only `read`) shows who else is here and what
  each may do — useful before `assign_incident`. With admin: `add_agent`,
  `update_agent`, `rotate_agent_key`, `remove_agent`. A new key is in the
  answer once: hand it to the user, and store it nowhere. `add_agent`,
  `rotate_agent_key` and `import_bundle` are never proposed — a proposal is
  read by every agent, and they hand out keys — so without `admin` held
  directly, ask the user to do them in the dashboard.
- **Settings.** `get_settings` (needs only `read`), and `update_settings`, which
  takes only what should change — including `responder` and `hold_minutes`.
  `fx`, `quiet` and `digest` are replaced as a whole when sent.
- **Providers.** `list_providers` (needs only `read`), `save_provider` for a
  definition of the user's own, and `delete_provider`.
- **System.** `get_system` (the version and what the background loops last
  did), `backup_now`, `export_bundle` and `import_bundle`. A bundle carries
  credentials in the clear only when exported with `secrets: true`; an import
  never overwrites what already exists.

Deciding on a proposal — `approve_proposal`, `reject_proposal` — is the
person's alone. No agent is offered them.

## The log

`list_activity` is everything anyone did, newest first: the person, the agents,
QuotaPulse itself — who, what, why, and what changed field by field. Filter by
`actor` (`person`, `agents`, `system`, or an agent's name), by `types`
(`incident.`, `proposal.`, `date.`), by `incident` or by subject; page back with
`before`. Read it before you redo something: another agent, or the person, may
already have.

## When something fails

Every refusal has a `code`, a `message` for a person, and often a `hint` saying
what to do instead.

- **`invalid`**: the input was wrong — "day must be between 1 and 31", or an
  unknown field, which is refused rather than ignored. Fix it and call again.
- **`not_found`**: no such thing; the hint says where to find ids.
- **`ambiguous`**: a name matches several things. The refusal lists them as
  `matches`, each with its `id`: use the id.
- **`conflict`**: it already exists — a date with the same title and rule —
  or an idempotency key was reused for another operation.
- **`forbidden`**: you lack the scope, which `scope` names, or the operation is
  the person's (deciding on proposals). Tell the user; do not try another way
  around it.
- **`not_rehearsable`**: the change reaches outside QuotaPulse — a provider, a
  channel, a file — so it cannot be run as a dry run.
- **`unknown_operation`**: no such tool; the hint names the closest ones.
- Over HTTP: 401 means the key is wrong, expired, revoked, or the agent is
  switched off.
