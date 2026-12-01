// A problem's own page: /incidents/:id. Where a hand-over or an approval
// notification lands, and where any problem's story is told in full —
// who owns it, what they said, what was sent — with what can be done
// about it now.
//
//   the headline      the server's sentence, and how the problem stands
//   the hand-over     an agent's note to the person, first when there is one
//   the ask           on an approval: what the agent asks, rehearsed
//   what to do        acknowledge, take, give, note — as the server allows
//   what it is about  the meter or the date, with the way there
//   what happened     the timeline, oldest first
import { Check, Compass, Gauge, MessageSquarePlus, UserRoundCheck, Users, CalendarDays } from 'lucide-preact';
import { useEffect, useState } from 'preact/hooks';
import { acknowledgeIncident, assignIncident, getIncidentPage, noteIncident, takeIncident } from '../../api/endpoints';
import type { IncidentPage, LogEntry } from '../../api/types';
import { ActorBadge, actorName, Button, Card, Chip, cx, EmptyState, ErrorState, LinkButton, PageHeader, Section, Select, Skeleton, StatusDot, toast } from '../../components';
import { errorText } from '../../errors';
import { formatAgo, formatDateTime } from '../../format';
import { useQuery, useTitle } from '../../hooks';
import { t } from '../../i18n';
import { Link } from '../../router';
import type { PageProps } from '../../routes';
import { agents } from '../../state/agents';
import { overview } from '../../state/overview';
import { useResource } from '../../state/resource';
import { AskCard } from './ask';
import { EntryRow } from './entries';

const TOPICS = ['incidents', 'activity', 'meters', 'reminders'] as const;

export default function IncidentPageView({ params }: PageProps) {
  const id = params.id ?? '';
  useResource(agents);
  const page = useQuery(`incident:${id}`, (signal) => getIncidentPage(id, signal), TOPICS);
  const data = page.settled ? page.data : undefined;
  useTitle(data ? data.incident.headline : t('agents.incident.title'));

  if (!data) {
    if (page.error) {
      return page.error.status === 404 ? (
        <EmptyState icon={Compass} title={t('common.state.notFound.title')} action={<LinkButton href="/">{t('common.nav.now')}</LinkButton>}>
          {t('agents.incident.notFound')}
        </EmptyState>
      ) : (
        <ErrorState error={page.error} onRetry={page.reload} />
      );
    }
    return (
      <div class="inc" aria-busy="true">
        <Skeleton width="min(100%, 420px)" height="34px" />
        <Skeleton class="inc-loading" height="200px" />
      </div>
    );
  }
  return <Incident data={data} reload={page.reload} />;
}

function Incident({ data, reload }: { data: IncidentPage; reload: () => void }) {
  const incident = data.incident;
  const open = incident.state === 'open';
  const can = new Set(data.can);
  const handoff = lastOf(data.timeline, 'incident.handed_over');
  const handedToYou = incident.assignee?.kind === 'person' && handoff !== undefined;

  // A write answers before the stream says what changed; read again now.
  const after = async (work: () => Promise<unknown>, done?: string) => {
    try {
      await work();
      if (done) toast(done);
      reload();
      void overview.load();
    } catch (cause) {
      toast.error(errorText(cause));
    }
  };

  return (
    <div class="inc">
      <PageHeader
        title={
          <span class="inc__title">
            <StatusDot status={open ? incident.severity : 'ok'} iconOnly size={20} />
            <span>{incident.headline}</span>
          </span>
        }
        subtitle={
          <span class="inc__sub dotted">
            <Chip tone={open ? (incident.severity === 'critical' ? 'critical' : incident.severity === 'warning' ? 'warning' : 'neutral') : 'ok'}>
              {t(open ? 'agents.incident.state.open' : 'agents.incident.state.resolved')}
            </Chip>
            <time dateTime={incident.opened_at} title={formatDateTime(incident.opened_at)}>
              {t('agents.incident.opened', { ago: formatAgo(incident.opened_at) })}
            </time>
            {incident.resolved_at && (
              <time dateTime={incident.resolved_at} title={formatDateTime(incident.resolved_at)}>
                {t('agents.incident.resolved', { ago: formatAgo(incident.resolved_at) })}
              </time>
            )}
          </span>
        }
      />

      {!data.proposal && <Owner data={data} />}

      {handedToYou && handoff && (
        <Card class="inc-handoff">
          <p class="inc-handoff__who">
            <ActorBadge actor={handoff.actor} />
            <span>{t('agents.incident.handoff.verb')}</span>
          </p>
          {handoff.note && <blockquote class="inc-handoff__note">{handoff.note}</blockquote>}
        </Card>
      )}

      {data.proposal && <AskCard proposal={data.proposal} full onDecided={() => reload()} />}

      {incident.detail && !data.proposal && <p class="inc__detail">{incident.detail}</p>}

      {open && !data.proposal && (
        <Actions
          data={data}
          onAck={(reason) => after(() => acknowledgeIncident(incident.id, reason))}
          onTake={() => after(() => takeIncident(incident.id), t('agents.taken'))}
          onGive={(to, name) => after(() => assignIncident(incident.id, to), t('agents.action.give.done', { name }))}
          onNote={(text) => after(() => noteIncident(incident.id, text))}
          can={can}
        />
      )}

      <About data={data} />

      <Section title={t('agents.incident.timeline')}>
        {data.timeline.length === 0 ? (
          <p class="inc__empty">{t('agents.incident.timeline.none')}</p>
        ) : (
          <Card>
            <ul class="entries">
              {data.timeline.map((entry, index) => (
                <EntryRow key={entry.id ?? `n${index}`} entry={entry} link={false} />
              ))}
            </ul>
          </Card>
        )}
      </Section>
    </div>
  );
}

function lastOf(timeline: LogEntry[], type: string): LogEntry | undefined {
  for (let i = timeline.length - 1; i >= 0; i--) if (timeline[i]?.type === type) return timeline[i];
  return undefined;
}

/** Who has it, and who acknowledged it. */
function Owner({ data }: { data: IncidentPage }) {
  const { assignee, acknowledged_by: ackedBy } = data.incident;
  let line: string;
  if (!assignee) line = t('agents.owner.none');
  else if (assignee.kind === 'person') line = t('agents.owner.you');
  else line = t('agents.owner.agent', { name: assignee.name });
  return (
    <p class="inc-owner">
      {assignee ? <ActorBadge actor={assignee} nameless /> : <Users size={14} class="inc-owner__nobody" aria-hidden="true" />}
      <span class="inc-owner__line">{line}</span>
      {ackedBy && (
        <span class="inc-owner__acked">
          <Check size={13} aria-hidden="true" />
          {t('agents.owner.acked', { name: actorName(ackedBy) })}
        </span>
      )}
    </p>
  );
}

function Actions({ data, can, onAck, onTake, onGive, onNote }: {
  data: IncidentPage;
  can: Set<string>;
  onAck: (reason?: string) => Promise<void>;
  onTake: () => Promise<void>;
  onGive: (to: string, name: string) => Promise<void>;
  onNote: (text: string) => Promise<void>;
}) {
  const [writing, setWriting] = useState(false);
  const [text, setText] = useState('');
  const [busy, setBusy] = useState(false);
  useEffect(() => setText(''), [data.incident.id]);
  const incident = data.incident;
  const takers = (agents.data.value ?? []).filter((agent) => agent.kind === 'agent' && agent.enabled && agent.id !== incident.assignee?.id);

  const run = async (work: () => Promise<void>) => {
    setBusy(true);
    try {
      await work();
    } finally {
      setBusy(false);
    }
  };

  return (
    <Card class="inc-actions">
      <div class="inc-actions__row">
        {can.has('acknowledge') && (
          <Button variant="primary" size="sm" icon={Check} disabled={busy} onClick={() => void run(() => onAck(text.trim() || undefined))}>
            {t('common.action.ack')}
          </Button>
        )}
        {can.has('take_incident') && (
          <Button size="sm" icon={UserRoundCheck} disabled={busy} onClick={() => void run(onTake)}>
            {t('agents.action.take')}
          </Button>
        )}
        {can.has('assign_incident') && (
          <Select
            class="inc-give"
            aria-label={t('agents.action.give.title')}
            value=""
            disabled={busy}
            onChange={(to) => {
              const name = to === 'person' ? t('agents.action.give.you') : to === 'nobody' ? t('agents.action.give.nobody') : (takers.find((agent) => agent.id === to)?.name ?? to);
              void run(() => onGive(to, name));
            }}
            options={[
              { value: '', label: t('agents.action.give') },
              ...(incident.assignee?.kind === 'person' ? [] : [{ value: 'person', label: t('agents.action.give.you') }]),
              ...takers.map((agent) => ({ value: agent.id, label: agent.name })),
              ...(incident.assignee ? [{ value: 'nobody', label: t('agents.action.give.nobody') }] : []),
            ]}
          />
        )}
        {can.has('note_incident') && !writing && (
          <Button size="sm" variant="ghost" icon={MessageSquarePlus} onClick={() => setWriting(true)}>
            {t('agents.action.note')}
          </Button>
        )}
      </div>
      {writing && (
        <form
          class="inc-note"
          onSubmit={(event) => {
            event.preventDefault();
            if (text.trim() === '') return;
            void run(async () => {
              await onNote(text.trim());
              setText('');
              setWriting(false);
            });
          }}
        >
          <label class="sr-only" for="inc-note">
            {t('agents.action.note')}
          </label>
          <textarea id="inc-note" rows={3} value={text} placeholder={t('agents.action.note.placeholder')} onInput={(event) => setText(event.currentTarget.value)} autoFocus />
          <div class="inc-note__actions">
            <Button size="sm" variant="ghost" onClick={() => setWriting(false)} disabled={busy}>
              {t('common.action.cancel')}
            </Button>
            <Button size="sm" type="submit" busy={busy} disabled={text.trim() === ''}>
              {t('agents.action.note.add')}
            </Button>
          </div>
        </form>
      )}
    </Card>
  );
}

/** The meter or the date the problem is about, and the way there. */
function About({ data }: { data: IncidentPage }) {
  const incident = data.incident;
  let body = null;
  if (data.meter) {
    body = (
      <Link class="inc-about" href={`/meters/${data.meter.id}`}>
        <Gauge size={18} aria-hidden="true" />
        <span class="inc-about__text">
          <span class="inc-about__name">{data.meter.name}</span>
          <span class="inc-about__line">{data.meter.summary}</span>
        </span>
        <span class="inc-about__go">{t('agents.incident.open.meter')}</span>
      </Link>
    );
  } else if (data.date) {
    body = (
      <Link class="inc-about" href={`/dates?open=${data.date.id}`}>
        <CalendarDays size={18} aria-hidden="true" />
        <span class="inc-about__text">
          <span class="inc-about__name">{data.date.title}</span>
          <span class="inc-about__line">{data.date.rule}</span>
        </span>
        <span class="inc-about__go">{t('agents.incident.open.date')}</span>
      </Link>
    );
  } else if (incident.subject_type === 'account') {
    body = (
      <LinkButton size="sm" href={`/meters#${incident.subject_id}`}>
        {t('agents.incident.open.account')}
      </LinkButton>
    );
  } else if (incident.subject_type === 'channel') {
    body = (
      <LinkButton size="sm" href="/settings/channels">
        {t('agents.incident.open.channels')}
      </LinkButton>
    );
  }
  if (!body) return null;
  return (
    <Section title={t('agents.incident.about')} class={cx('inc-about-section')}>
      {body}
    </Section>
  );
}
