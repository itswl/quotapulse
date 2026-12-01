import { Bot, Plug, UserRound, Activity as Pulse } from 'lucide-preact';
import type { Actor as ActorRef } from '../api/types';
import { t } from '../i18n';
import { cx } from './cx';

/** The name the person reads for whoever did something: "You", an agent's
 *  name, or QuotaPulse. */
export function actorName(actor: ActorRef | null | undefined): string {
  if (!actor) return '';
  if (actor.kind === 'person') return t('agents.actor.you');
  if (actor.kind === 'system') return t('agents.actor.system');
  return actor.name;
}

/**
 * Who did something, as a mark and a name: a person, an agent, an
 * integration, or QuotaPulse itself. Agents are told apart from people at a
 * glance everywhere they appear — on a problem, in the log, on an ask.
 */
export function ActorBadge({ actor, integration = false, size = 'md', nameless = false, class: extra }: {
  actor: ActorRef | null | undefined;
  /** The agent is an integration: a script rather than an agent. */
  integration?: boolean;
  size?: 'sm' | 'md';
  /** Only the mark, the name for screen readers. */
  nameless?: boolean;
  class?: string;
}) {
  if (!actor) return null;
  const Icon = actor.kind === 'person' ? UserRound : actor.kind === 'system' ? Pulse : integration ? Plug : Bot;
  const name = actorName(actor);
  return (
    <span class={cx('actor', `actor--${actor.kind}`, size === 'sm' && 'actor--sm', extra)}>
      <span class="actor__mark" aria-hidden="true">
        <Icon size={size === 'sm' ? 12 : 14} />
      </span>
      <span class={nameless ? 'sr-only' : 'actor__name'}>{name}</span>
    </span>
  );
}
