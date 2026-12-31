// SPDX-License-Identifier: Apache-2.0
// What people let the agents of a mailbox send without a review of each message.
import { createSignal, For, Show } from 'solid-js';
import {
  AgentSendAuthorizationState as RuleState,
  AgentSendLimitMode as LimitMode,
  AgentSendRecipientMode as SendTo,
  type AgentSendAuthorization,
  MailboxClass,
  type Mailbox,
  type SenderIdentity,
} from '@workfort/proto';
import { APIError, type Client } from './client';
import { AUTHORIZATION, COPY, named, NONE, SEND_LIMIT, SEND_TO } from './copy';
import { on } from './events';
import { createForm, MANY, shown } from './form';
import { canonical, canonicalList, showActor, when } from './format';
import { MailboxPicker, readable } from './mailboxes';
import { useDesk } from './nav';
import { createQuery } from './query';
import { ActionDialog, Button, Choice, createList, Facts, ListTable, Notice, State, Text, Trouble, usage, type Option } from './ui';

/** The safer choice is first, and is the one that a new rule starts with. */
const RECIPIENTS: Option[] = [SendTo.ALLOWLIST, SendTo.ANY].map((v) => ({ value: String(v), label: named(SEND_TO, v) }));
const LIMITS: Option[] = [LimitMode.LIMITED, LimitMode.UNLIMITED].map((v) => ({ value: String(v), label: named(SEND_LIMIT, v) }));
const MOST = 3;

const active = (a: AgentSendAuthorization): boolean => a.state === RuleState.ACTIVE;

function Standing(props: { of: AgentSendAuthorization }) {
  return <State color={active(props.of) ? 'success' : 'default'}>{named(AUTHORIZATION, props.of.state)}</State>;
}

/** What the contract's numbers can hold. */
const INT64 = 2n ** 63n - 1n;
const INT32 = 2n ** 31n - 1n;

/** A limit as it was typed. Text that is no limit is never taken for "none". */
function readLimit(text: string, most: bigint): bigint | undefined | 'wrong' {
  const digits = text.trim();
  if (!digits) return undefined;
  if (!/^\d+$/.test(digits)) return 'wrong';
  const n = BigInt(digits);
  return n >= 1n && n <= most ? n : 'wrong';
}

interface LimitValue {
  text: string;
  /** Somebody chose to remove the limit that was there. */
  cleared: boolean;
}

/** One limit. One that was saved goes away only with its button, not when its field is empty. */
function Limit(props: { label: string; was: bigint | number | undefined; value: LimitValue; onChange: (value: LimitValue) => void }) {
  const kept = () => props.was !== undefined && !props.value.cleared;
  return (
    <>
      <void-field label={props.label} required={kept()}>
        <void-input
          type="text"
          inputmode="numeric"
          pattern="0*[1-9][0-9]*"
          autocomplete="off"
          placeholder={kept() ? undefined : COPY.unlimited}
          prop:required={kept()}
          prop:value={props.value.text}
          ref={on<{ value: string }>('void-input', (d) => props.onChange({ ...props.value, text: d.value }))}
        />
      </void-field>
      <Show when={kept()}>
        <void-actions>
          <Button size="sm" variant="ghost" label={`${COPY.clearLimit}: ${props.label}`} onPress={() => props.onChange({ text: '', cleared: true })}>
            {COPY.clearLimit}
          </Button>
        </void-actions>
      </Show>
    </>
  );
}

/** Asks again, then ends a rule for good. */
function Revokes(props: { of: AgentSendAuthorization; name: string; size?: 'sm' | 'md'; onDone: () => void }) {
  const { client } = useDesk();
  const [asking, setAsking] = createSignal(false, { ownedWrite: true });
  const run = async () => {
    try {
      await client.revokeAuthorization(props.of);
    } catch (err) {
      if (!(err instanceof APIError) || err.status !== 409) throw err;
      // Somebody changed it. It has to end all the same, whatever it says now.
      const now = await client.authorization(props.of);
      if (active(now)) await client.revokeAuthorization(now);
    }
    props.onDone();
  };
  return (
    <>
      <Button color="error" size={props.size} label={`${COPY.revokeRule}: ${props.name}`} onPress={() => setAsking(true)}>
        {COPY.revokeRule}
      </Button>
      <Show when={asking()}>
        <ActionDialog title={COPY.revokeTitle} action={COPY.revoke} color="error" run={run} onClose={() => setAsking(false)}>
          <p>{COPY.revokeBody}</p>
        </ActionDialog>
      </Show>
    </>
  );
}

/** What was sent under a rule. It is counted without limits too. */
function Usage(props: { of: AgentSendAuthorization }) {
  const { client } = useDesk();
  const { answer, reload } = createQuery(
    () => props.of.id,
    (_, signal) => client.authorizationUsage(props.of, signal),
  );
  // Numbers that are left from before don't count without limits.
  const limits = () => (props.of.limits?.mode === LimitMode.LIMITED ? props.of.limits : undefined);
  return (
    <>
      <Trouble answer={answer()} reload={reload} />
      <Show when={answer().data}>
        {(u) => (
          <>
            <Show when={active(props.of) && u().retryAfter}>
              <Notice color="warning">{COPY.quota}</Notice>
            </Show>
            <Facts
              of={[
                usage(COPY.sentThisHour, u().hourlyUsed, limits()?.hourlyRecipientLimit),
                usage(COPY.sentToday, u().dailyUsed, limits()?.dailyRecipientLimit),
              ]}
            />
          </>
        )}
      </Show>
    </>
  );
}

const limitTexts = (a: AgentSendAuthorization): string[] => {
  if (a.limits?.mode !== LimitMode.LIMITED) return [named(SEND_LIMIT, a.limits?.mode ?? LimitMode.UNSPECIFIED)];
  const { hourlyRecipientLimit: hour, dailyRecipientLimit: day, maxRecipientsPerMessage: each } = a.limits;
  return ([[COPY.hourlyLimit, hour], [COPY.dailyLimit, day], [COPY.maxPerMessage, each]] as const).filter(([, n]) => n !== undefined).map(([label, n]) => `${label}: ${n}`);
};

const recipientTexts = (a: AgentSendAuthorization): string[] =>
  a.recipients?.mode === SendTo.ALLOWLIST ? a.recipients.allowedAddresses : [named(SEND_TO, a.recipients?.mode ?? SendTo.UNSPECIFIED)];

/** Makes a rule, changes one, or shows one that has ended. */
function RuleDialog(props: { item?: AgentSendAuthorization; mailbox: Mailbox; senders: readonly SenderIdentity[]; nameOf: (sender: string) => string; close: () => void }) {
  const { client } = useDesk();
  const it = props.item;
  const was = it?.limits;
  const start = (n: bigint | number | undefined): LimitValue => ({ text: shown(n), cleared: false });
  // An agent's mailbox has one agent. A person's has those that its owner gave access.
  const anyAgent = props.mailbox.mailboxClass !== MailboxClass.AGENT;
  const form = createForm({
    agent: '',
    sender: '',
    // Until somebody writes one, it follows the sender.
    replyTo: it?.replyToAddress as string | undefined,
    sendTo: it?.recipients?.mode === SendTo.ANY ? SendTo.ANY : SendTo.ALLOWLIST,
    allowed: (it?.recipients?.allowedAddresses ?? []).join('\n'),
    limit: was?.mode === LimitMode.UNLIMITED ? LimitMode.UNLIMITED : LimitMode.LIMITED,
    hourly: start(was?.hourlyRecipientLimit),
    daily: start(was?.dailyRecipientLimit),
    each: start(was?.maxRecipientsPerMessage),
  });
  const f = form.values;
  type Values = ReturnType<typeof f>;
  const usable = () => props.senders.filter((s) => s.verified && s.enabled);
  const senderOf = (v: Values) => usable().find((s) => s.id === v.sender) ?? (usable().length === 1 ? usable()[0] : undefined);
  const replyToOf = (v: Values) => canonical(v.replyTo ?? (senderOf(v)?.replyToAddress || senderOf(v)?.address || ''));
  const limitsOf = (v: Values) => [readLimit(v.hourly.text, INT64), readLimit(v.daily.text, INT64), readLimit(v.each.text, INT32)] as const;
  const agentOf = (v: Values) => (anyAgent ? v.agent.trim() : props.mailbox.assignedAgentId);
  const incomplete = (v: Values) => {
    if (!it && (!senderOf(v) || !agentOf(v))) return true;
    if (!replyToOf(v) || (v.sendTo === SendTo.ALLOWLIST && canonicalList(v.allowed).length === 0)) return true;
    return v.limit === LimitMode.LIMITED && (limitsOf(v).includes('wrong') || limitsOf(v).every((n) => n === undefined));
  };
  const run = () => {
    const now = form.now();
    const recipients = { mode: now.sendTo, allowedAddresses: now.sendTo === SendTo.ALLOWLIST ? canonicalList(now.allowed) : [] };
    const limited = now.limit === LimitMode.LIMITED;
    const [hourly, daily, each] = limitsOf(now).map((n) => (limited && n !== 'wrong' ? n : undefined));
    const all = { hourlyRecipientLimit: hourly, dailyRecipientLimit: daily, maxRecipientsPerMessage: each === undefined ? undefined : Number(each) };
    if (!it) {
      return client.createAuthorization(props.mailbox.id, {
        agentId: agentOf(now),
        senderIdentityId: senderOf(now)!.id,
        replyToAddress: replyToOf(now),
        recipients,
        limits: { mode: now.limit, ...all },
      });
    }
    // A limit that isn't in the request stays, so removing one has to be said.
    const changed = <T,>(to: T | undefined, before: T | undefined) => (to === before ? undefined : to);
    const clears = (v: LimitValue, before: unknown) => limited && before !== undefined && v.cleared && !v.text.trim();
    return client.updateAuthorization(it, {
      expectedRevision: it.revision,
      replyToAddress: replyToOf(now),
      recipients,
      limits: {
        mode: now.limit,
        hourlyRecipientLimit: changed(all.hourlyRecipientLimit, was?.hourlyRecipientLimit),
        dailyRecipientLimit: changed(all.dailyRecipientLimit, was?.dailyRecipientLimit),
        maxRecipientsPerMessage: changed(all.maxRecipientsPerMessage, was?.maxRecipientsPerMessage),
      },
      clearHourlyRecipientLimit: clears(now.hourly, was?.hourlyRecipientLimit),
      clearDailyRecipientLimit: clears(now.daily, was?.dailyRecipientLimit),
      clearMaxRecipientsPerMessage: clears(now.each, was?.maxRecipientsPerMessage),
    });
  };

  const facts = () => [
    [COPY.mailbox, props.mailbox.name] as const,
    ...(it || !anyAgent ? [[COPY.agent, it?.agentId ?? props.mailbox.assignedAgentId] as const] : []),
    ...(it ? ([[COPY.sender, props.nameOf(it.senderIdentityId)], [COPY.authorizedBy, showActor(it.authorizedBy)]] as const) : []),
  ];
  if (it && !active(it)) {
    return (
      <ActionDialog title={props.nameOf(it.senderIdentityId)} onClose={props.close}>
        <Facts
          of={[
            ...facts(),
            [COPY.status, () => <Standing of={it} />],
            [COPY.revokedBy, showActor(it.revokedBy)],
            [COPY.updated, when(it.updatedAt)],
            [COPY.replyTo, it.replyToAddress],
            [COPY.recipients, recipientTexts(it).join(', ')],
            [COPY.sendingLimits, limitTexts(it).join(', ')],
          ]}
        />
        <Usage of={it} />
      </ActionDialog>
    );
  }
  return (
    <ActionDialog
      title={it ? props.nameOf(it.senderIdentityId) : COPY.allowSending}
      action={COPY.saveRule}
      disabled={incomplete(f())}
      run={run}
      onClose={props.close}
      more={it && <Revokes of={it} name={props.nameOf(it.senderIdentityId)} onDone={props.close} />}
    >
      <Facts of={facts()} />
      <Show when={it}>
        <Usage of={it!} />
      </Show>
      <Show when={!it && anyAgent}>
        <Text label={COPY.agent} required value={f().agent} onInput={form.set('agent')} />
      </Show>
      <Show when={!it}>
        <Choice
          label={COPY.sender}
          value={senderOf(f())?.id ?? ''}
          options={[...(senderOf(f()) ? [] : [{ value: '', label: NONE }]), ...usable().map((s) => ({ value: s.id, label: s.address }))]}
          onChange={form.set('sender')}
        />
      </Show>
      <Text label={COPY.replyTo} required value={f().replyTo ?? replyToOf(f())} onInput={form.set('replyTo')} onChange={(v) => form.set('replyTo')(canonical(v))} />
      <Choice label={COPY.recipients} value={String(f().sendTo)} options={RECIPIENTS} onChange={(v) => form.set('sendTo')(Number(v))} />
      <Show when={f().sendTo === SendTo.ALLOWLIST}>
        <void-field label={COPY.approvedAddresses} required>
          <void-textarea
            autosize
            rows={3}
            max-rows={10}
            autocapitalize="off"
            autocorrect="off"
            spellcheck="false"
            prop:value={f().allowed}
            ref={(el: HTMLElement) => {
              on<{ value: string }>('void-input', (d) => form.set('allowed')(d.value))(el);
              // Leaving the field shows the addresses as they will be saved.
              on<{ value: string }>('void-change', (d) => form.set('allowed')(canonicalList(d.value).join('\n')))(el);
            }}
          />
          <void-field-helper>{COPY.addressHelp}</void-field-helper>
        </void-field>
      </Show>
      <Choice label={COPY.sendingLimits} value={String(f().limit)} options={LIMITS} onChange={(v) => form.set('limit')(Number(v))} />
      <Show when={f().limit === LimitMode.LIMITED}>
        <Limit label={COPY.hourlyLimit} was={was?.hourlyRecipientLimit} value={f().hourly} onChange={form.set('hourly')} />
        <Limit label={COPY.dailyLimit} was={was?.dailyRecipientLimit} value={f().daily} onChange={form.set('daily')} />
        <Limit label={COPY.maxPerMessage} was={was?.maxRecipientsPerMessage} value={f().each} onChange={form.set('each')} />
      </Show>
      <Show when={f().sendTo === SendTo.ANY || f().limit === LimitMode.UNLIMITED}>
        <Notice color="warning">{COPY.unrestricted}</Notice>
      </Show>
    </ActionDialog>
  );
}

/** More pages than any mailbox has. */
const MOST_PAGES = 100;

/** All senders of a mailbox. It fails rather than leave some out. */
async function allSenders(client: Client, mailbox: string, signal: AbortSignal): Promise<SenderIdentity[]> {
  const items: SenderIdentity[] = [];
  const seen = new Set<string>();
  let token = '';
  do {
    seen.add(token);
    const page = await client.senders(mailbox, { token, size: MANY }, signal);
    signal.throwIfAborted();
    items.push(...page.items);
    token = page.next;
  } while (!seen.has(token) && seen.size < MOST_PAGES);
  if (token) throw new APIError(502, 'the list of senders does not end');
  return items;
}

function Rules(props: { mailbox: Mailbox }) {
  const { client } = useDesk();
  const box = props.mailbox;
  const list = createList(
    () => box.id,
    (page, signal) => client.authorizations(box.id, page, signal),
  );
  const senders = createQuery(
    () => box.id,
    (id, signal) => allSenders(client, id, signal),
  );
  const nameOf = (id: string) => senders.answer().data?.find((s) => s.id === id)?.address ?? id;
  const [open, setOpen] = createSignal<{ item?: AgentSendAuthorization } | undefined>(undefined, { ownedWrite: true });
  const close = () => {
    setOpen(undefined);
    list.reload();
  };
  const recipients = (a: AgentSendAuthorization) => {
    const all = recipientTexts(a);
    return all.slice(0, MOST).join(', ') + (all.length > MOST ? ` +${all.length - MOST}` : '');
  };
  return (
    <>
      {/* Who may not see the rules can't make one either. */}
      <Show when={list.answer().data}>
        <void-actions>
          <Button variant="filled" onPress={() => setOpen({})}>
            {COPY.allowSending}
          </Button>
        </void-actions>
        <Trouble answer={senders.answer()} reload={senders.reload} />
      </Show>
      <ListTable
        list={list}
        label={COPY.tabs.sending}
        empty={COPY.emptySending}
        columns={[COPY.sender, COPY.agent, COPY.replyTo, COPY.recipients, COPY.sendingLimits, COPY.status, COPY.authorizedBy, COPY.actions]}
      >
        {(a) => (
          <tr>
            <td>
              <Button size="sm" variant="ghost" onPress={() => setOpen({ item: a })}>
                {nameOf(a.senderIdentityId)}
              </Button>
            </td>
            <td>{a.agentId}</td>
            <td>{a.replyToAddress}</td>
            <td>{recipients(a)}</td>
            <td>
              <For each={limitTexts(a)}>{(text) => <div>{text}</div>}</For>
            </td>
            <td>
              <Standing of={a} />
            </td>
            <td>{showActor(a.authorizedBy)}</td>
            <td>
              <Show when={active(a)}>
                <Revokes of={a} name={nameOf(a.senderIdentityId)} size="sm" onDone={list.reload} />
              </Show>
            </td>
          </tr>
        )}
      </ListTable>
      <Show when={open()} keyed>
        {(o: { item?: AgentSendAuthorization }) => (
          <RuleDialog item={o.item} mailbox={box} senders={senders.answer().data ?? []} nameOf={nameOf} close={close} />
        )}
      </Show>
    </>
  );
}

/** The rules of one mailbox at a time. It starts with one that the caller may decide about. */
export function Sending(props: { mailbox: string }) {
  const { client } = useDesk();
  const [picked, setPicked] = createSignal('', { ownedWrite: true });
  const list = createList(
    () => 'sending',
    (page, signal) => client.mailboxes(page, signal),
    MANY,
  );
  const id = () => picked() || props.mailbox;
  const chosen = createQuery(id, async (mailbox, signal) => (mailbox ? client.mailbox(mailbox, signal) : undefined));
  return (
    <void-stack>
      <MailboxPicker list={list} value={id()} chosen={chosen.answer().data} only={readable} onChange={setPicked} />
      <Trouble answer={chosen.answer()} reload={chosen.reload} />
      <Show when={chosen.answer().data} keyed>
        {(m: Mailbox) => <Rules mailbox={m} />}
      </Show>
    </void-stack>
  );
}
