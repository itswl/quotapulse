// A log entry as the person reads it, and what a change changed: shared by
// an incident's timeline, the log, and what an agent asks for.
//
// The summary, the note and the field names are the server's and the
// agents' own words; only the frame around them is written here.
import { ChevronDown, ChevronUp, Send } from 'lucide-preact';
import { useState } from 'preact/hooks';
import type { Change, LogEntry } from '../../api/types';
import { ActorBadge, Button, cx } from '../../components';
import { formatAgo, formatClock, formatDateTime } from '../../format';
import { t } from '../../i18n';
import { Link } from '../../router';
import { agentById } from '../../state/agents';

/** A value as it reads in a change: short, and empty said as empty. */
export function shown(value: unknown): string {
  if (value === null || value === undefined || value === '') return t('agents.log.change.empty');
  if (typeof value === 'string') return value;
  if (typeof value === 'number' || typeof value === 'boolean') return String(value);
  const text = JSON.stringify(value);
  return text.length > 80 ? `${text.slice(0, 77)}…` : text;
}

/** What a change changed, field by field: before, then after. */
export function ChangeList({ changes, created, removed }: { changes?: Change[]; created?: boolean; removed?: boolean }) {
  if (created) return <p class="changes__whole">{t('agents.ask.created')}</p>;
  if (removed) return <p class="changes__whole changes__whole--gone">{t('agents.ask.removed')}</p>;
  if (!changes || changes.length === 0) return <p class="changes__whole">{t('agents.ask.nothing')}</p>;
  return (
    <dl class="changes">
      {changes.map((change) => (
        <div class="changes__row" key={change.field}>
          <dt class="changes__field">
            <code>{change.field}</code>
          </dt>
          <dd class="changes__values">
            <span class="changes__before">{shown(change.before)}</span>
            <span class="changes__arrow" aria-hidden="true">
              →
            </span>
            <span class="changes__after">{shown(change.after)}</span>
          </dd>
        </div>
      ))}
    </dl>
  );
}

/** Where an entry is best followed up: its incident, or what it is about. */
export function entryHref(entry: LogEntry): string | null {
  if (entry.incident_id) return `/incidents/${entry.incident_id}`;
  const subject = entry.subject;
  if (!subject?.id) return null;
  switch (subject.type) {
    case 'meter':
      return `/meters/${subject.id}`;
    case 'account':
      return `/meters#${subject.id}`;
    case 'reminder':
      return `/dates?open=${subject.id}`;
    case 'channel':
      return '/settings/channels';
    case 'agent':
      return '/settings/agents';
    case 'proposal':
      return null;
  }
  return null;
}

/**
 * One entry: who, what happened in a sentence, what they said, and — on a
 * change — what it changed, folded away until asked for. A notification in
 * an incident's timeline reads the same, quieter.
 */
export function EntryRow({ entry, link = true, timeOnly = false }: { entry: LogEntry; link?: boolean; timeOnly?: boolean }) {
  const [open, setOpen] = useState(false);
  const notification = entry.type.startsWith('notification.');
  const changes = entry.changes ?? [];
  const href = link ? entryHref(entry) : null;
  const integration = entry.actor.kind === 'agent' && agentById(entry.actor.id)?.kind === 'integration';
  const via = entry.actor.via && entry.actor.via !== 'system' ? t(`agents.via.${entry.actor.via as 'mcp' | 'api' | 'dashboard'}`) : '';
  return (
    <li class={cx('entry', notification && 'entry--quiet', `entry--${entry.actor.kind}`)}>
      <span class="entry__who">
        {notification ? (
          <span class="entry__send" aria-hidden="true">
            <Send size={12} />
          </span>
        ) : (
          <ActorBadge actor={entry.actor} integration={integration} size="sm" nameless />
        )}
      </span>
      <div class="entry__body">
        <p class="entry__summary">{href ? <Link href={href}>{entry.summary}</Link> : entry.summary}</p>
        {entry.note && <blockquote class="entry__note">{entry.note}</blockquote>}
        {open && <ChangeList changes={changes} created={entry.data?.created === true} removed={entry.data?.removed === true} />}
        <p class="entry__meta">
          <time dateTime={entry.at} title={formatDateTime(entry.at)}>
            {timeOnly ? formatClock(entry.at) : formatAgo(entry.at)}
          </time>
          {via && <span>{via}</span>}
          {changes.length > 0 && (
            <Button variant="ghost" size="sm" class="entry__more" icon={open ? ChevronUp : ChevronDown} aria-expanded={open} onClick={() => setOpen(!open)}>
              {t(open ? 'agents.log.changes.hide' : 'agents.log.changes')}
            </Button>
          )}
        </p>
      </div>
    </li>
  );
}
