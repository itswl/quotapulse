// Agents: who acts beside the person, what each may do — directly, or only
// by asking first — and who answers first when something goes wrong. A key
// is shown exactly once, right after it is made, with what to paste where.
//
// What an agent did is in the log; each row links there.
import { Bot, KeyRound, Plug, Plus, Power, ScrollText, SquarePen, Trash2 } from 'lucide-preact';
import type { TargetedEvent } from 'preact';
import { useEffect, useRef, useState } from 'preact/hooks';
import { ApiError } from '../../api/client';
import { addAgent, removeAgent, rotateAgentKey, updateAgent, updateSettings } from '../../api/endpoints';
import type { AgentInput, AgentKind, AgentView, NewAgent, Scope } from '../../api/types';
import { Banner, Button, Card, Chip, ConfirmDialog, Dialog, EmptyState, ErrorState, Field, Input, Menu, Section, Segmented, Select, Skeleton, toast } from '../../components';
import { errorText } from '../../errors';
import { addDays, dayOf, dayStart, formatAgo, formatDateTime, formatDayOf, toMs } from '../../format';
import { useAction } from '../../hooks';
import { t, type TKey } from '../../i18n';
import { navigate } from '../../router';
import { agents } from '../../state/agents';
import { now } from '../../state/clock';
import { useResource } from '../../state/resource';
import { settings } from '../../state/settings';
import { mcpConfig } from './logic';
import { CopyButton, DateInput, Group, Labelled, Snippet } from './parts';

const SCOPES: readonly Scope[] = ['read', 'act', 'ingest', 'admin'];
const SCOPE_WORDS: Record<Scope, { label: TKey; help: TKey }> = {
  read: { label: 'settings.scope.read', help: 'settings.scope.read.help' },
  act: { label: 'settings.scope.act', help: 'settings.scope.act.help' },
  ingest: { label: 'settings.scope.ingest', help: 'settings.scope.ingest.help' },
  admin: { label: 'settings.scope.admin', help: 'settings.scope.admin.help' },
};
const scopeLabel = (scope: Scope): string => t(SCOPE_WORDS[scope].label);

/** How far an agent may go with one scope. */
type Level = 'no' | 'ask' | 'yes';

export function AgentsSection() {
  useResource(agents);
  useResource(settings);
  const [editing, setEditing] = useState<AgentView | 'new' | null>(null);
  const [fresh, setFresh] = useState<{ key: NewAgent; rotated: boolean } | null>(null);
  const list = agents.data.value;

  const create = (
    <Button variant="primary" size="sm" icon={Plus} onClick={() => setEditing('new')}>
      {t('agents.new')}
    </Button>
  );

  return (
    <>
      <p class="st-intro">{t('agents.intro')}</p>
      {fresh && <FreshKey fresh={fresh.key} rotated={fresh.rotated} onDone={() => setFresh(null)} />}

      <Section title={t('agents.list.title')} meta={list && list.length > 0 ? <span class="num">{list.length}</span> : undefined} action={list && list.length > 0 ? create : undefined}>
        {!list ? (
          agents.error.value ? (
            <ErrorState compact error={agents.error.value} onRetry={() => void agents.load()} />
          ) : (
            <div class="st-list" aria-busy="true">
              {[0, 1].map((index) => (
                <Skeleton key={index} height="96px" />
              ))}
            </div>
          )
        ) : list.length === 0 ? (
          <Card>
            <EmptyState compact icon={Bot} title={t('agents.empty.title')} action={create}>
              {t('agents.empty.body')}
            </EmptyState>
          </Card>
        ) : (
          <ul class="st-list">
            {list.map((agent) => (
              <AgentRow key={agent.id} agent={agent} fresh={agent.id === fresh?.key.agent.id} onEdit={() => setEditing(agent)} onKey={(key) => setFresh({ key, rotated: true })} />
            ))}
          </ul>
        )}
      </Section>

      {list && list.some((agent) => agent.kind === 'agent') && <ResponderCard list={list} />}

      <AgentDialog
        editing={editing}
        onClose={() => setEditing(null)}
        onSaved={(made) => {
          setEditing(null);
          if (made) setFresh({ key: made, rotated: false });
          void agents.load();
        }}
      />
    </>
  );
}

// ---------- the list ----------

function AgentRow({ agent, fresh, onEdit, onKey }: { agent: AgentView; fresh: boolean; onEdit: () => void; onKey: (key: NewAgent) => void }) {
  const [confirming, setConfirming] = useState<'rotate' | 'remove' | null>(null);
  const expired = agent.expires_at != null && toMs(agent.expires_at) <= now.value;
  const off = !agent.enabled || expired;

  const rotate = useAction(async () => {
    const key = await rotateAgentKey(agent.id);
    setConfirming(null);
    onKey(key);
  });
  const remove = useAction(async () => {
    await removeAgent(agent.id);
    agents.set((list) => list?.filter((each) => each.id !== agent.id));
    setConfirming(null);
    toast(t('agents.removed', { name: agent.name }));
  });
  const switchTo = async (enabled: boolean) => {
    try {
      const updated = await updateAgent(agent.id, { enabled });
      agents.set((list) => list?.map((each) => (each.id === agent.id ? updated : each)));
      toast(t(enabled ? 'agents.enabled' : 'agents.disabled', { name: agent.name }));
    } catch (cause) {
      toast.error(errorText(cause));
    }
  };
  const Icon = agent.kind === 'integration' ? Plug : Bot;

  return (
    <li class={off ? 'st-item ag-item is-off' : 'st-item ag-item'}>
      <span class="st-item__icon">
        <Icon size={18} />
      </span>
      <div class="st-item__text">
        <p class="st-item__name">
          <span class="st-item__title">{agent.name}</span>
          <Chip>{t(agent.kind === 'agent' ? 'agents.kind.agent' : 'agents.kind.integration')}</Chip>
          {agent.responder && <Chip tone="accent">{t('agents.row.responder')}</Chip>}
          {fresh && <Chip tone="accent">{t('settings.tokens.row.new')}</Chip>}
          {!agent.enabled && <Chip tone="warning">{t('agents.row.off')}</Chip>}
          {expired && <Chip tone="critical">{t('agents.row.expired')}</Chip>}
        </p>
        {agent.description && <p class="ag-item__about">{agent.description}</p>}
        <p class="st-item__chips">
          {agent.scopes.map((scope) => (
            <Chip key={scope} title={t(SCOPE_WORDS[scope].help)}>
              {scopeLabel(scope)}
            </Chip>
          ))}
          {agent.propose.length > 0 && <span class="ag-item__asks">{t('agents.row.asks')}</span>}
          {agent.propose.map((scope) => (
            <Chip key={scope} tone="info" title={t('agents.form.access.help')}>
              {scopeLabel(scope)}
            </Chip>
          ))}
        </p>
        <p class="st-item__meta">
          <code class="st-prefix" title={t('agents.row.prefix')}>
            {agent.key_prefix}
          </code>
          {agent.open_work > 0 && <span>{t('agents.row.work', { n: agent.open_work })}</span>}
          {agent.last_seen_at ? (
            <time dateTime={agent.last_seen_at} title={formatDateTime(agent.last_seen_at)}>
              {t('agents.row.seen', { ago: formatAgo(agent.last_seen_at) })}
            </time>
          ) : (
            <span>{t('agents.row.unseen')}</span>
          )}
          {agent.expires_at && !expired && (
            <time dateTime={agent.expires_at} title={formatDateTime(agent.expires_at)}>
              {t('agents.row.expires', { date: formatDayOf(agent.expires_at) })}
            </time>
          )}
        </p>
      </div>
      <div class="st-item__actions">
        <Button size="sm" icon={SquarePen} onClick={onEdit}>
          {t('agents.action.edit')}
        </Button>
        <Menu
          label={t('agents.row.actions', { name: agent.name })}
          entries={[
            { label: t('agents.action.log'), icon: ScrollText, onSelect: () => navigate(`/activity/log?actor=${encodeURIComponent(agent.id)}`) },
            { label: t('agents.action.rotate'), icon: KeyRound, onSelect: () => setConfirming('rotate') },
            { label: t(agent.enabled ? 'agents.action.disable' : 'agents.action.enable'), icon: Power, onSelect: () => void switchTo(!agent.enabled) },
            { separator: true },
            { label: t('agents.action.remove'), icon: Trash2, danger: true, onSelect: () => setConfirming('remove') },
          ]}
        />
      </div>
      <ConfirmDialog
        open={confirming === 'rotate'}
        onClose={() => setConfirming(null)}
        title={t('agents.rotate.title', { name: agent.name })}
        confirmLabel={t('agents.action.rotate')}
        busy={rotate.busy}
        error={rotate.error === undefined ? undefined : errorText(rotate.error)}
        onConfirm={() => void rotate.run()}
      >
        <p>{t('agents.rotate.body')}</p>
      </ConfirmDialog>
      <ConfirmDialog
        open={confirming === 'remove'}
        onClose={() => setConfirming(null)}
        title={t('agents.remove.title', { name: agent.name })}
        confirmLabel={t('agents.action.remove')}
        busy={remove.busy}
        error={remove.error === undefined ? undefined : errorText(remove.error)}
        onConfirm={() => void remove.run()}
      >
        <p>{t('agents.remove.body')}</p>
      </ConfirmDialog>
    </li>
  );
}

// ---------- who answers first ----------

function ResponderCard({ list }: { list: AgentView[] }) {
  const current = settings.data.value?.responder;
  const able = list.filter((agent) => agent.kind === 'agent' && agent.enabled && (agent.scopes.includes('act') || agent.scopes.includes('admin')));
  const save = async (patch: { agent?: string; hold_minutes?: number }) => {
    if (!current) return;
    const responder = { ...current, ...patch };
    try {
      const saved = await updateSettings({ responder });
      settings.set(saved);
      void agents.load();
      toast(t('agents.responder.saved'));
    } catch (cause) {
      toast.error(errorText(cause));
    }
  };
  const holds = [5, 10, 15, 30, 60];
  return (
    <Section title={t('agents.responder.title')}>
      <Card class="ag-responder">
        <p class="ag-responder__body">{t('agents.responder.body')}</p>
        {current && (
          <div class="st-form__row">
            <Field label={t('agents.responder.agent')} help={able.length === 0 ? t('agents.responder.cannot') : undefined}>
              <Select
                value={current.agent}
                onChange={(agent) => void save({ agent })}
                options={[{ value: '', label: t('agents.responder.none') }, ...able.map((agent) => ({ value: agent.id, label: agent.name }))]}
              />
            </Field>
            <Field label={t('agents.responder.hold')}>
              <Select
                value={String(current.hold_minutes)}
                onChange={(value) => void save({ hold_minutes: Number(value) })}
                options={Array.from(new Set([...holds, current.hold_minutes]))
                  .sort((a, b) => a - b)
                  .map((n) => ({ value: String(n), label: t('agents.responder.hold.value', { n }) }))}
              />
            </Field>
          </div>
        )}
      </Card>
    </Section>
  );
}

// ---------- adding and editing ----------

type Expiry = 'never' | 'keep' | '7' | '30' | '90' | '365' | 'date';

function AgentDialog({ editing, onClose, onSaved }: { editing: AgentView | 'new' | null; onClose: () => void; onSaved: (made: NewAgent | null) => void }) {
  const [busy, setBusy] = useState(false);
  useEffect(() => {
    if (!editing) setBusy(false);
  }, [editing]);
  const title = editing === 'new' || editing === null ? t('agents.form.new') : t('agents.form.edit', { name: editing.name });
  return (
    <Dialog open={editing !== null} onClose={onClose} title={title} description={editing === 'new' ? t('agents.form.body') : undefined} busy={busy}>
      {editing !== null && <AgentForm key={editing === 'new' ? 'new' : editing.id} agent={editing === 'new' ? null : editing} onBusy={setBusy} onCancel={onClose} onSaved={onSaved} />}
    </Dialog>
  );
}

function levelOf(agent: AgentView | null, scope: Scope): Level {
  if (!agent) return scope === 'read' ? 'yes' : 'no';
  if (agent.scopes.includes(scope)) return 'yes';
  if (agent.propose.includes(scope)) return 'ask';
  return 'no';
}

function AgentForm({ agent, onBusy, onCancel, onSaved }: { agent: AgentView | null; onBusy: (busy: boolean) => void; onCancel: () => void; onSaved: (made: NewAgent | null) => void }) {
  const [name, setName] = useState(agent?.name ?? '');
  const [kind, setKind] = useState<AgentKind>(agent?.kind ?? 'agent');
  const [description, setDescription] = useState(agent?.description ?? '');
  const [levels, setLevels] = useState<Record<Scope, Level>>(() => ({
    read: levelOf(agent, 'read'),
    act: levelOf(agent, 'act'),
    ingest: levelOf(agent, 'ingest'),
    admin: levelOf(agent, 'admin'),
  }));
  const [expiry, setExpiry] = useState<Expiry>(agent ? 'keep' : 'never');
  const [day, setDay] = useState('');
  const [problems, setProblems] = useState<Record<string, string>>({});
  const today = dayOf(now.value);

  const save = useAction(async () => {
    const found: Record<string, string> = {};
    if (name.trim() === '') found.name = t('settings.form.required', { field: t('agents.form.name') });
    // An integration asks for nothing: what it may not do directly, it may not do.
    const effective = (scope: Scope): Level => (kind === 'integration' && levels[scope] === 'ask' ? 'no' : levels[scope]);
    const scopes = SCOPES.filter((scope) => effective(scope) === 'yes');
    const propose = SCOPES.filter((scope) => effective(scope) === 'ask');
    if (scopes.length + propose.length === 0) found.access = t('agents.form.access.none');
    const input: AgentInput = { name: name.trim(), kind, description: description.trim(), scopes, propose };
    if (expiry === 'date') {
      if (day === '') found.day = t('settings.tokens.form.expiry.pick');
      else if (dayStart(addDays(day, 1)) <= now.value) found.day = t('settings.tokens.form.expiry.past');
      else input.expires_at = new Date(dayStart(addDays(day, 1)) - 1000).toISOString();
    } else if (expiry === 'never') {
      if (agent) input.expires_at = '';
    } else if (expiry !== 'keep') {
      input.expires_at = new Date(now.value + Number(expiry) * 86_400_000).toISOString();
    }
    setProblems(found);
    if (Object.keys(found).length > 0) return;

    onBusy(true);
    try {
      if (agent) {
        const updated = await updateAgent(agent.id, input);
        agents.set((list) => list?.map((each) => (each.id === agent.id ? updated : each)));
        toast(t('agents.saved'));
        onSaved(null);
      } else {
        onSaved(await addAgent(input));
      }
    } catch (cause) {
      if (cause instanceof ApiError && cause.code === 'invalid' && /^an agent named /.test(cause.message)) {
        setProblems({ name: t('agents.form.name.taken') });
        return;
      }
      throw cause;
    } finally {
      onBusy(false);
    }
  });

  const submit = (event: TargetedEvent<HTMLFormElement>) => {
    event.preventDefault();
    void save.run();
  };
  const expiries: Expiry[] = agent ? ['keep', 'never', '30', '90', '365', 'date'] : ['never', '7', '30', '90', '365', 'date'];
  const expiryLabel = (each: Expiry): string => (each === 'keep' ? (agent?.expires_at ? t('agents.row.expires', { date: formatDayOf(agent.expires_at) }) : t('settings.tokens.form.expiry.never')) : t(`settings.tokens.form.expiry.${each}`));

  return (
    <form class="st-form" onSubmit={submit} noValidate>
      <Field label={t('agents.form.name')} help={t('agents.form.name.help')} error={problems.name || undefined}>
        <Input
          value={name}
          onInput={(value) => {
            setName(value);
            if (problems.name) setProblems({ ...problems, name: '' });
          }}
          maxLength={80}
          autoComplete="off"
          autoFocus={!agent}
          data-1p-ignore
        />
      </Field>
      <Field label={t('agents.form.kind')} help={t(kind === 'agent' ? 'agents.kind.agent.help' : 'agents.kind.integration.help')}>
        <Segmented
          value={kind}
          onChange={setKind}
          options={[
            { value: 'agent', label: t('agents.kind.agent') },
            { value: 'integration', label: t('agents.kind.integration') },
          ]}
        />
      </Field>
      <Field label={t('agents.form.description')} help={t('agents.form.description.help')} optional>
        <Input value={description} onInput={setDescription} maxLength={500} autoComplete="off" />
      </Field>

      <Group label={t('agents.form.access')} help={kind === 'agent' ? t('agents.form.access.help') : undefined} error={problems.access || undefined}>
        <div class="ag-levels">
          {SCOPES.map((scope) => {
            // Reading needs no approval: there is nothing to approve.
            const choices: Level[] = scope === 'read' || kind === 'integration' ? ['no', 'yes'] : ['no', 'ask', 'yes'];
            const value = choices.includes(levels[scope]) ? levels[scope] : 'no';
            return (
              <div class="ag-level" key={scope}>
                <div class="ag-level__text">
                  <p class="ag-level__name">
                    {scopeLabel(scope)} <code>{scope}</code>
                  </p>
                  <p class="ag-level__help">{t(SCOPE_WORDS[scope].help)}</p>
                </div>
                <Segmented
                  aria-label={scopeLabel(scope)}
                  value={value}
                  onChange={(next) => {
                    setLevels({ ...levels, [scope]: next });
                    if (problems.access) setProblems({ ...problems, access: '' });
                  }}
                  options={choices.map((each) => ({ value: each, label: t(`agents.level.${each}`) }))}
                />
              </div>
            );
          })}
        </div>
      </Group>

      <div class="st-form__row">
        <Field label={t('settings.tokens.form.expiry')} help={expiry === 'never' ? t('settings.tokens.form.expiry.neverHelp') : undefined}>
          <Select value={expiry} onChange={setExpiry} options={expiries.map((each) => ({ value: each, label: expiryLabel(each) }))} />
        </Field>
        {expiry === 'date' && (
          <Labelled label={t('settings.tokens.form.expiry.day')} error={problems.day || undefined}>
            {(ids) => <DateInput {...ids} value={day} min={today} onInput={setDay} />}
          </Labelled>
        )}
      </div>

      {save.error !== undefined && (
        <p class="form-error" role="alert">
          {errorText(save.error)}
        </p>
      )}

      <div class="st-form__actions">
        <Button onClick={onCancel} disabled={save.busy}>
          {t('common.action.cancel')}
        </Button>
        <Button type="submit" variant="primary" busy={save.busy}>
          {t(agent ? 'agents.form.save' : 'agents.form.create')}
        </Button>
      </div>
    </form>
  );
}

// ---------- the one time a key is shown ----------

function FreshKey({ fresh, rotated, onDone }: { fresh: NewAgent; rotated: boolean; onDone: () => void }) {
  const heading = useRef<HTMLHeadingElement>(null);
  useEffect(() => {
    heading.current?.focus({ preventScroll: true });
    heading.current?.scrollIntoView({ block: 'start', behavior: 'smooth' });
  }, [fresh.key]);
  const origin = location.origin;
  const shell = [
    `export QUOTAPULSE_URL=${origin}`,
    `export QUOTAPULSE_TOKEN=${fresh.key}`,
    'quotapulse call whoami',
    `# or: curl -X POST $QUOTAPULSE_URL/api/v1/ops/whoami -H "Authorization: Bearer $QUOTAPULSE_TOKEN"`,
  ].join('\n');

  return (
    <Card class="st-fresh">
      <h2 class="st-card-title" tabIndex={-1} ref={heading}>
        {t(rotated ? 'agents.fresh.rotated' : 'agents.fresh.title', { name: fresh.agent.name })}
      </h2>
      <Banner tone="warning">{t('agents.fresh.once')}</Banner>

      <div class="st-secret">
        <code class="st-secret__value">{fresh.key}</code>
        <CopyButton text={fresh.key} label={t('agents.fresh.copy')} variant="primary" />
      </div>

      <h3 class="st-fresh__sub">{t('agents.fresh.use')}</h3>
      <Snippet title={t('agents.fresh.mcp')} note={t('agents.fresh.mcp.note')} text={mcpConfig(origin, fresh.key)} />
      <Snippet title={t('agents.fresh.cli')} note={t('agents.fresh.cli.note')} text={shell} />

      <div class="st-fresh__actions">
        <Button variant="primary" onClick={onDone}>
          {t('agents.fresh.done')}
        </Button>
      </div>
    </Card>
  );
}

