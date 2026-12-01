// The log: everything anyone did, by day, newest first — the person, the
// agents, QuotaPulse itself — with what they said and what they changed.
// It is the same log an agent reads as its feed; here it is told for the
// person.
//
//   /activity/log                 everyone
//   /activity/log?actor=agents    one kind of actor: person, agents, system
//   /activity/log?actor=agt_…     one agent, as Settings → Agents links here
import { ScrollText, X } from 'lucide-preact';
import { useMemo } from 'preact/hooks';
import { listActivity } from '../../api/endpoints';
import type { LogEntry } from '../../api/types';
import { Button, Card, EmptyState, ErrorState, FilterChip } from '../../components';
import { t, type TKey } from '../../i18n';
import { route, setQuery } from '../../router';
import { agentById, agents } from '../../state/agents';
import { timezone } from '../../state/clock';
import { useResource } from '../../state/resource';
import { EntryRow } from '../incident/entries';
import { groupByDay, type FetchOlder } from './logic';
import { usePaged } from './paged';
import { DayHeading, ListSkeleton, LoadMore } from './parts';

type Who = 'all' | 'person' | 'agents' | 'system';

const FILTERS: { id: Who; label: TKey }[] = [
  { id: 'all', label: 'agents.log.filter.all' },
  { id: 'person', label: 'agents.log.filter.you' },
  { id: 'agents', label: 'agents.log.filter.agents' },
  { id: 'system', label: 'agents.log.filter.system' },
];

const TOPICS = ['activity', 'incidents', 'settings', 'reminders', 'meters'] as const;

/** Pages back through the log by id, which orders it and is unique. */
function logPager(actor: string): FetchOlder<LogEntry> {
  return async (shown, limit) => {
    const last = shown[shown.length - 1];
    const page = await listActivity({ limit: Math.min(200, limit), ...(actor ? { actor } : {}), ...(last?.id ? { before: last.id } : {}) });
    return { items: page.events, more: page.more };
  };
}

export function Log() {
  useResource(agents);
  const asked = route.value.query.get('actor') ?? '';
  const who: Who | 'one' = asked === '' ? 'all' : asked === 'person' || asked === 'agents' || asked === 'system' ? asked : 'one';
  const pager = useMemo(() => logPager(asked), [asked]);
  const log = usePaged(`log:${asked}`, pager, TOPICS);
  const one = who === 'one' ? (agentById(asked)?.name ?? asked) : '';

  const filters = (
    <div class="filter-row ac-filters" role="group" aria-label={t('activity.filter.label')}>
      {FILTERS.map((each) => (
        <FilterChip key={each.id} pressed={who === each.id} onClick={() => setQuery({ actor: each.id === 'all' ? null : each.id })}>
          {t(each.label)}
        </FilterChip>
      ))}
      {who === 'one' && (
        <Button size="sm" variant="ghost" icon={X} onClick={() => setQuery({ actor: null })}>
          {one}
        </Button>
      )}
    </div>
  );

  if (!log.items) {
    return (
      <>
        {filters}
        {log.error ? <ErrorState error={log.error} onRetry={log.reload} /> : <ListSkeleton />}
      </>
    );
  }
  if (log.items.length === 0) {
    return (
      <>
        {filters}
        {who === 'all' ? (
          <EmptyState icon={ScrollText} title={t('agents.log.none.title')}>
            {t('agents.log.none.body')}
          </EmptyState>
        ) : (
          <EmptyState compact title={t('agents.log.none.filtered')} />
        )}
      </>
    );
  }
  return (
    <>
      {filters}
      {groupByDay(log.items, (entry) => entry.at, timezone.value).map((group) => (
        <section key={group.day} class="ac-daygroup">
          <DayHeading day={group.day} level={2} />
          <Card>
            <ul class="entries">
              {group.items.map((entry) => (
                <EntryRow key={entry.id} entry={entry} timeOnly />
              ))}
            </ul>
          </Card>
        </section>
      ))}
      <LoadMore paged={log} />
    </>
  );
}
