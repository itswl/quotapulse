// What an agent asks the person to decide: who asks, why, what the change
// would do — rehearsed when it was asked — and a way to approve or reject
// it, with a word for the agent. On Now it is a card with the decision at
// hand; on the incident's own page it shows everything.
import { Check, X } from 'lucide-preact';
import { useState } from 'preact/hooks';
import { approveProposal, rejectProposal } from '../../api/endpoints';
import type { ProposalView } from '../../api/types';
import { ActorBadge, Banner, Button, cx, toast } from '../../components';
import { errorText } from '../../errors';
import { formatAgo, formatDateTime, formatIn } from '../../format';
import { t } from '../../i18n';
import { Link } from '../../router';
import { overview } from '../../state/overview';
import { ChangeList, EntryRow } from './entries';

/** A destructive operation, by name: it says so before it is approved. */
const destroys = (op: string): boolean => op.startsWith('delete_') || op.startsWith('remove_');

export function AskCard({ proposal, full = false, onDecided }: { proposal: ProposalView; full?: boolean; onDecided?: (next: ProposalView) => void }) {
  const [note, setNote] = useState('');
  const [busy, setBusy] = useState<'approve' | 'reject' | null>(null);
  const [writing, setWriting] = useState(false);
  const decide = async (how: 'approve' | 'reject') => {
    setBusy(how);
    try {
      const next = await (how === 'approve' ? approveProposal(proposal.id, note.trim() || undefined) : rejectProposal(proposal.id, note.trim() || undefined));
      if (next.state === 'failed') toast.error(t('agents.ask.failed', { error: next.error ?? '' }));
      else toast(t(next.state === 'approved' ? 'agents.ask.approved' : 'agents.ask.rejected'));
      onDecided?.(next);
      void overview.load();
    } catch (cause) {
      toast.error(errorText(cause));
    } finally {
      setBusy(null);
    }
  };
  const subject = proposal.subject?.name;
  const pending = proposal.state === 'pending';
  const created = proposal.events?.some((entry) => entry.data?.created === true) ?? false;
  const removed = destroys(proposal.op);

  return (
    <article class={cx('ask', full && 'ask--full', !pending && 'ask--decided')}>
      <header class="ask__head">
        <ActorBadge actor={proposal.agent} />
        <span class="ask__verb">{t('agents.ask.verb')}</span>
      </header>
      <h3 class="ask__what">
        {proposal.title}
        {subject && <span class="ask__subject"> · {subject}</span>}
      </h3>
      <p class="ask__why">{proposal.reason ? `“${proposal.reason}”` : t('agents.ask.none')}</p>
      {proposal.would && <p class="ask__would">{proposal.would}</p>}

      {full && (
        <>
          {removed && <Banner tone="critical">{t('agents.ask.destructive')}</Banner>}
          <section class="ask__part" aria-label={t('agents.ask.would')}>
            <h4 class="ask__label">{t('agents.ask.would')}</h4>
            <ChangeList changes={proposal.changes} created={created} removed={removed && (proposal.changes?.length ?? 0) === 0} />
          </section>
          {(proposal.events ?? []).filter((entry) => entry.type.startsWith('incident.')).length > 0 && (
            <section class="ask__part" aria-label={t('agents.ask.sets')}>
              <h4 class="ask__label">{t('agents.ask.sets')}</h4>
              <ul class="entries entries--compact">
                {(proposal.events ?? [])
                  .filter((entry) => entry.type.startsWith('incident.'))
                  .map((entry, index) => (
                    <EntryRow key={index} entry={{ ...entry, incident_id: undefined }} link={false} />
                  ))}
              </ul>
            </section>
          )}
          <details class="ask__input">
            <summary>{t('agents.ask.input')}</summary>
            <pre>
              <code>{JSON.stringify({ operation: proposal.op, input: proposal.input }, null, 2)}</code>
            </pre>
          </details>
        </>
      )}

      {pending ? (
        <footer class="ask__decide">
          {writing ? (
            <label class="ask__note">
              <span class="sr-only">{t('agents.ask.note', { name: proposal.agent.name })}</span>
              <textarea rows={2} value={note} placeholder={t('agents.ask.note.placeholder')} onInput={(event) => setNote(event.currentTarget.value)} />
            </label>
          ) : (
            <Button variant="ghost" size="sm" class="ask__add-note" onClick={() => setWriting(true)}>
              {t('agents.ask.note', { name: proposal.agent.name })}
            </Button>
          )}
          <span class="ask__buttons">
            <Button size="sm" icon={X} busy={busy === 'reject'} disabled={busy !== null} onClick={() => void decide('reject')}>
              {t('agents.ask.reject')}
            </Button>
            <Button size="sm" variant="primary" icon={Check} busy={busy === 'approve'} disabled={busy !== null} onClick={() => void decide('approve')}>
              {t('agents.ask.approve')}
            </Button>
          </span>
          {!full && proposal.incident_id && (
            <Link class="ask__open" href={`/incidents/${proposal.incident_id}`}>
              {t('agents.ask.open')}
            </Link>
          )}
          <time class="ask__expires" dateTime={proposal.expires_at} title={formatDateTime(proposal.expires_at)}>
            {t('agents.ask.expires', { when: formatIn(proposal.expires_at) })}
          </time>
        </footer>
      ) : (
        <footer class="ask__outcome">
          <p>
            {proposal.state === 'approved' && t('agents.ask.approved')}
            {proposal.state === 'rejected' && t('agents.ask.rejected')}
            {proposal.state === 'failed' && t('agents.ask.failed', { error: proposal.error ?? '' })}
            {proposal.state === 'withdrawn' && t('agents.ask.withdrawn', { name: proposal.agent.name })}
            {proposal.state === 'expired' && t('agents.ask.expired')}
            {proposal.decided_at && <span class="ask__when"> · {formatAgo(proposal.decided_at)}</span>}
          </p>
          {proposal.decision_note && <blockquote class="entry__note">{proposal.decision_note}</blockquote>}
        </footer>
      )}
    </article>
  );
}
