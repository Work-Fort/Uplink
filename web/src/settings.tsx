// SPDX-License-Identifier: Apache-2.0
// Connections, domains, senders, mailboxes and suppressions. Fields and values
// are named after the contract (words, valueWords) until they get copy.
import type { JSX } from '@solidjs/web';
import { createSignal, For, Show } from 'solid-js';
import { timestampFromDate } from '@bufbuild/protobuf/wkt';
import {
  DomainVerificationStatus,
  DomainVerificationStatusSchema,
  MailboxClass,
  MailboxClassSchema,
  MailDirection,
  ProviderAdapterKind,
  ProviderAdapterKindSchema,
  SuppressionReasonSchema,
  type DnsRecord,
  type Domain,
  type Mailbox,
  type OutboundLimits,
  type ProviderConnection,
  type SenderIdentity,
  type SuppressionEntry,
} from '@workfort/proto';
import type { Page, PageRequest } from './client';
import { COPY, NONE, valueWords, words } from './copy';
import { on } from './events';
import { readList, showAddress, when } from './format';
import { MailboxBadges, MailboxPicker } from './mailboxes';
import { useDesk } from './nav';
import { createQuery } from './query';
import { TABS, type Tab } from './route';
import { ActionDialog, Badge, Button, Choice, createAction, createList, Facts, Failure, ListTable, Notice, Search, Switch, Text, type List, type Option } from './ui';

/** Enough for all connections and domains of a Fort, which don't grow with its people. */
const MANY = 100;

/** The form's values, each under its name in the contract. */
function createForm<T extends object>(start: T) {
  const [values, setValues] = createSignal<{ of: T }>({ of: start }, { ownedWrite: true });
  let now = start;
  return {
    values: () => values().of,
    now: () => now,
    set: <K extends keyof T>(name: K) => (value: T[K]) => {
      now = { ...now, [name]: value };
      setValues({ of: now });
    },
  };
}

const cap = (text: string): bigint | undefined => (/^\d+$/.test(text.trim()) ? BigInt(text.trim()) : undefined);
const shown = (n: bigint | number | undefined): string => (n === undefined ? '' : String(n));
const enumOptions = (of: Parameters<typeof valueWords>[0]): Option[] =>
  of.values.filter((v) => v.number !== 0).map((v) => ({ value: String(v.number), label: valueWords(of, v.number) }));

/** A list with a button that adds to it. Choosing a row opens it. */
function Section<T extends { id: string }>(props: {
  tab: Tab;
  add: string;
  columns: readonly string[];
  ask: (page: PageRequest, signal: AbortSignal) => Promise<Page<T>>;
  of?: string;
  filter?: JSX.Element;
  title: (item: T) => string;
  cells: (item: T) => readonly JSX.Element[];
  dialog: (item: T | undefined, close: () => void, list: List<T>) => JSX.Element;
}) {
  const list = createList(
    () => JSON.stringify([props.tab, props.of ?? '']),
    (page, signal) => props.ask(page, signal),
  );
  const [open, setOpen] = createSignal<{ item?: T } | undefined>(undefined, { ownedWrite: true });
  const close = () => {
    setOpen(undefined);
    list.reload();
  };
  return (
    <void-stack>
      <void-actions>
        <Button variant="filled" onPress={() => setOpen({})}>
          {props.add}
        </Button>
      </void-actions>
      {props.filter}
      <ListTable list={list} label={COPY.tabs[props.tab]} empty={NONE} columns={props.columns}>
        {(item) => (
          <tr>
            <td>
              <Button size="sm" variant="ghost" onPress={() => setOpen({ item })}>
                {props.title(item)}
              </Button>
            </td>
            <For each={props.cells(item)}>{(cell) => <td>{cell}</td>}</For>
          </tr>
        )}
      </ListTable>
      <Show when={open()} keyed>
        {(o: { item?: T }) => props.dialog(o.item, close, list)}
      </Show>
    </void-stack>
  );
}

/** Asks again before something is deleted. */
function Deletes(props: { name: string; run: () => Promise<unknown>; onClose: () => void }) {
  const [asking, setAsking] = createSignal(false, { ownedWrite: true });
  return (
    <>
      <Button color="error" onPress={() => setAsking(true)}>
        {COPY.delete}
      </Button>
      <Show when={asking()}>
        <ActionDialog title={COPY.delete} action={COPY.delete} color="error" run={props.run} onClose={() => setAsking(false)}>
          <p>{props.name}</p>
        </ActionDialog>
      </Show>
    </>
  );
}

function ProviderDialog(props: { item?: ProviderConnection; close: () => void }) {
  const { client } = useDesk();
  const it = props.item;
  const form = createForm({
    name: it?.name ?? '',
    kind: it?.adapterKind ?? ProviderAdapterKind.RESEND,
    ref: it?.credentialRef ?? '',
    enabled: it?.enabled ?? true,
    daily: shown(it?.fortDailyRecipientCap),
    monthly: shown(it?.fortMonthlyRecipientCap),
  });
  const quota = createQuery(
    () => it?.id ?? '',
    async (id, signal) => (id ? client.providerQuota(id, signal) : undefined),
  );
  const f = form.values;
  const run = () => {
    const now = form.now();
    const caps = [cap(now.daily), cap(now.monthly)] as const;
    if (!it) {
      return client.createProvider({
        name: now.name,
        adapterKind: now.kind,
        credentialRef: now.ref,
        enabled: now.enabled,
        fortDailyRecipientCap: caps[0],
        fortMonthlyRecipientCap: caps[1],
      });
    }
    return client.updateProvider(it.id, {
      expectedRevision: it.revision,
      name: now.name,
      // The same one again would make every domain prove itself anew.
      credentialRef: now.ref === it.credentialRef ? undefined : now.ref,
      enabled: now.enabled,
      fortDailyRecipientCap: { recipients: caps[0] },
      fortMonthlyRecipientCap: { recipients: caps[1] },
    });
  };
  return (
    <ActionDialog
      title={it?.name ?? COPY.addProvider}
      action={COPY.save}
      run={run}
      onClose={props.close}
      more={it && <Deletes name={it.name} run={() => client.deleteProvider(it).then(props.close)} onClose={props.close} />}
    >
      <Show when={(quota.answer().data?.throttleState ?? 0) > 1}>
        <Notice color="warning">{COPY.quota}</Notice>
      </Show>
      <Text label={words('name')} required value={f().name} onInput={form.set('name')} />
      <Choice
        label={words('adapter_kind')}
        disabled={it !== undefined}
        value={String(f().kind)}
        options={enumOptions(ProviderAdapterKindSchema)}
        onChange={(v) => form.set('kind')(Number(v))}
      />
      <Text label={words('credential_ref')} required helper={COPY.secretHelp} value={f().ref} onInput={form.set('ref')} />
      <Text label={words('fort_daily_recipient_cap')} type="number" value={f().daily} onInput={form.set('daily')} />
      <Text label={words('fort_monthly_recipient_cap')} type="number" value={f().monthly} onInput={form.set('monthly')} />
      <Switch label={words('enabled')} checked={f().enabled} onChange={form.set('enabled')} />
      <Show when={quota.answer().data}>
        {(q) => (
          <Facts
            of={[
              [words('fort_daily_used'), shown(q().fortDailyUsed)],
              [words('fort_monthly_used'), shown(q().fortMonthlyUsed)],
              [words('retry_after'), when(q().retryAfter)],
            ]}
          />
        )}
      </Show>
    </ActionDialog>
  );
}

function Status(props: { of: DomainVerificationStatus | undefined }) {
  const status = () => props.of ?? DomainVerificationStatus.UNSPECIFIED;
  const color = () =>
    status() === DomainVerificationStatus.VERIFIED ? 'success' : status() === DomainVerificationStatus.FAILED ? 'error' : 'default';
  return <Badge color={color()}>{valueWords(DomainVerificationStatusSchema, status())}</Badge>;
}

function Records(props: { label: string; status?: DomainVerificationStatus; records: readonly DnsRecord[] }) {
  return (
    <void-section>
      <h3>{props.label}</h3>
      <div>
        <Status of={props.status} />
      </div>
      <Show when={props.records.length > 0}>
        <void-table compact scrollable aria-label={props.label}>
          <table>
            <thead>
              <tr>
                <For each={['type', 'name', 'value', 'priority', 'status']}>{(name) => <th>{words(name)}</th>}</For>
              </tr>
            </thead>
            <tbody>
              <For each={props.records}>
                {(r) => (
                  <tr>
                    <td>{r.type}</td>
                    <td>
                      <code>{r.name}</code>
                    </td>
                    <td>
                      <code>{r.value}</code>
                    </td>
                    <td>{shown(r.priority)}</td>
                    <td>
                      <Status of={r.status} />
                    </td>
                  </tr>
                )}
              </For>
            </tbody>
          </table>
        </void-table>
      </Show>
    </void-section>
  );
}

function DomainDialog(props: { item?: Domain; close: () => void }) {
  const { client } = useDesk();
  const [item, setItem] = createSignal(props.item, { ownedWrite: true });
  let it = props.item;
  const form = createForm({ domain: it?.domain ?? '', outbound: it?.outboundConnectionId ?? '', inbound: it?.inboundConnectionId ?? '' });
  const connections = createQuery(
    () => 'connections',
    (_, signal) => client.providers({ token: '', size: MANY }, signal),
  );
  const checking = createAction();
  const verify = (direction: MailDirection) => () => void checking.run(async () => setItem((it = await client.verifyDomain(it!, direction))));
  const f = form.values;
  const options = (chosen: string): Option[] => {
    const found = (connections.answer().data?.items ?? []).map((c) => ({ value: c.id, label: c.name }));
    const missing = chosen && !found.some((o) => o.value === chosen) ? [{ value: chosen, label: chosen }] : [];
    return [{ value: '', label: NONE }, ...missing, ...found];
  };
  const run = () => {
    const now = form.now();
    const bound = { outboundConnectionId: now.outbound, inboundConnectionId: now.inbound };
    return it ? client.updateDomain(it.id, { ...bound, expectedRevision: it.revision }) : client.createDomain({ ...bound, domain: now.domain });
  };
  return (
    <ActionDialog
      title={props.item?.domain ?? COPY.addDomain}
      action={COPY.save}
      run={run}
      onClose={props.close}
      more={props.item && <Deletes name={props.item.domain} run={() => client.deleteDomain(it!).then(props.close)} onClose={props.close} />}
    >
      <Show when={!props.item}>
        <Text label={words('domain')} required value={f().domain} onInput={form.set('domain')} />
      </Show>
      <Choice label={words('outbound_connection')} value={f().outbound} options={options(f().outbound)} onChange={form.set('outbound')} />
      <Choice label={words('inbound_connection')} value={f().inbound} options={options(f().inbound)} onChange={form.set('inbound')} />
      <Show when={item()}>
        {(d) => (
          <>
            <void-actions>
              <Button disabled={checking.busy() || !d().outboundConnectionId} onPress={verify(MailDirection.OUTBOUND)}>
                {COPY.verifyOutbound}
              </Button>
              <Button disabled={checking.busy() || !d().inboundConnectionId} onPress={verify(MailDirection.INBOUND)}>
                {COPY.verifyInbound}
              </Button>
            </void-actions>
            <Failure error={checking.error()} />
            <Records label={words('outbound')} status={d().outboundVerification?.status} records={d().outboundVerification?.requiredDnsRecords ?? []} />
            <Records label={words('inbound')} status={d().inboundVerification?.status} records={d().inboundVerification?.requiredDnsRecords ?? []} />
          </>
        )}
      </Show>
    </ActionDialog>
  );
}

function SenderDialog(props: { item?: SenderIdentity; close: () => void }) {
  const { client } = useDesk();
  const it = props.item;
  const form = createForm({
    domain: it?.domainId ?? '',
    address: it?.address ?? '',
    name: it?.displayName ?? '',
    replyTo: it?.replyToAddress ?? '',
    mailbox: it?.mailboxId ?? '',
    enabled: it?.enabled ?? true,
  });
  const f = form.values;
  const domains = createQuery(
    () => (it ? '' : 'domains'),
    async (key, signal) => (key ? (await client.domains({ token: '', size: MANY }, signal)).items : []),
  );
  const run = () => {
    const now = form.now();
    const both = { displayName: now.name, replyToAddress: now.replyTo, enabled: now.enabled };
    return it
      ? client.updateSender(it.id, { ...both, expectedRevision: it.revision })
      : client.createSender({ ...both, domainId: now.domain, address: now.address, mailboxId: now.mailbox });
  };
  return (
    <ActionDialog
      title={it?.address ?? COPY.addSender}
      action={COPY.save}
      disabled={!it && (!f().domain || !f().mailbox)}
      run={run}
      onClose={props.close}
      more={it && <Deletes name={it.address} run={() => client.deleteSender(it).then(props.close)} onClose={props.close} />}
    >
      <Show when={!it}>
        <Choice
          label={words('domain')}
          value={f().domain}
          options={[{ value: '', label: NONE }, ...(domains.answer().data ?? []).map((d) => ({ value: d.id, label: d.domain }))]}
          onChange={form.set('domain')}
        />
        <Text label={words('address')} required value={f().address} onInput={form.set('address')} />
        <PickMailbox value={f().mailbox} onChange={form.set('mailbox')} />
      </Show>
      <Text label={words('display_name')} value={f().name} onInput={form.set('name')} />
      <Text label={COPY.replyTo} value={f().replyTo} onInput={form.set('replyTo')} />
      <Switch label={words('enabled')} checked={f().enabled} onChange={form.set('enabled')} />
    </ActionDialog>
  );
}

function PickMailbox(props: { value: string; onChange: (id: string) => void }) {
  const { client } = useDesk();
  const list = createList(
    () => 'pick',
    (page, signal) => client.mailboxes(page, signal),
    MANY,
  );
  const [chosen, setChosen] = createSignal<Mailbox | undefined>(undefined, { ownedWrite: true });
  return (
    <MailboxPicker
      list={list}
      value={props.value}
      chosen={chosen()}
      onChange={(id) => {
        setChosen(() => list.answer().data?.items.find((m) => m.id === id));
        props.onChange(id);
      }}
    />
  );
}

function MailboxDialog(props: { item?: Mailbox; close: () => void }) {
  const { client } = useDesk();
  const it = props.item;
  const limits = it?.outboundLimits;
  const start = {
    name: it?.name ?? '',
    addresses: (it?.addresses ?? []).join(', '),
    kind: it?.mailboxClass ?? MailboxClass.HUMAN,
    sensitive: it?.sensitive ?? false,
    agent: it?.assignedAgentId ?? '',
    daily: shown(limits?.dailyRecipientCap),
    hourly: shown(limits?.hourlyRecipientCap),
    each: shown(limits?.maxRecipientsPerMessage),
    recipients: (limits?.allowedRecipients ?? []).join(', '),
    domains: (limits?.allowedRecipientDomains ?? []).join(', '),
  };
  const form = createForm(start);
  const f = form.values;
  const run = () => {
    const now = form.now();
    const each = cap(now.each);
    const outboundLimits: Omit<OutboundLimits, '$typeName' | '$unknown'> = {
      dailyRecipientCap: cap(now.daily),
      hourlyRecipientCap: cap(now.hourly),
      maxRecipientsPerMessage: each === undefined ? undefined : Number(each),
      allowedRecipients: readList(now.recipients),
      allowedRecipientDomains: readList(now.domains),
    };
    if (it) {
      return client.updateMailbox(it.id, {
        expectedRevision: it.revision,
        name: now.name,
        // Only what changed: addresses need more rights on a sensitive mailbox.
        addresses: now.addresses === start.addresses ? undefined : { values: readList(now.addresses) },
        sensitive: now.sensitive === start.sensitive ? undefined : now.sensitive,
        outboundLimits,
      });
    }
    const agent = now.kind === MailboxClass.AGENT;
    return client.createMailbox({
      name: now.name,
      addresses: readList(now.addresses),
      mailboxClass: now.kind,
      sensitive: !agent && now.sensitive,
      assignedAgentId: agent ? now.agent : '',
      outboundLimits,
    });
  };
  const agent = () => f().kind === MailboxClass.AGENT;
  return (
    <ActionDialog title={it?.name ?? COPY.addMailbox} action={COPY.save} run={run} onClose={props.close}>
      <Text label={words('name')} required value={f().name} onInput={form.set('name')} />
      <Text label={words('addresses')} value={f().addresses} onInput={form.set('addresses')} />
      <Choice
        label={words('mailbox_class')}
        disabled={it !== undefined}
        value={String(f().kind)}
        options={enumOptions(MailboxClassSchema)}
        onChange={(v) => form.set('kind')(Number(v))}
      />
      <Show when={agent()}>
        <Text label={words('assigned_agent_id')} required disabled={it !== undefined} value={f().agent} onInput={form.set('agent')} />
      </Show>
      <Show when={!agent()}>
        <Switch label={COPY.sensitive} disabled={it?.sensitive} checked={f().sensitive} onChange={form.set('sensitive')} />
      </Show>
      <Text label={words('daily_recipient_cap')} type="number" value={f().daily} onInput={form.set('daily')} />
      <Text label={words('hourly_recipient_cap')} type="number" value={f().hourly} onInput={form.set('hourly')} />
      <Text label={words('max_recipients_per_message')} type="number" value={f().each} onInput={form.set('each')} />
      <Text label={words('allowed_recipients')} value={f().recipients} onInput={form.set('recipients')} />
      <Text label={words('allowed_recipient_domains')} value={f().domains} onInput={form.set('domains')} />
    </ActionDialog>
  );
}

function SuppressionDialog(props: { item?: SuppressionEntry; close: () => void }) {
  const { client } = useDesk();
  const it = props.item;
  const form = createForm({ address: '', until: '' });
  const f = form.values;
  if (it) {
    // One never changes: it can only be deleted.
    return (
      <ActionDialog title={it.address} action={COPY.delete} color="error" run={() => client.deleteSuppression(it)} onClose={props.close}>
        <Facts of={[[COPY.reason, valueWords(SuppressionReasonSchema, it.reason)], [COPY.expires, when(it.expiresAt)]]} />
      </ActionDialog>
    );
  }
  const run = () => {
    const { address, until } = form.now();
    return client.createSuppression({ address, expiresAt: until ? timestampFromDate(new Date(`${until}T00:00:00`)) : undefined });
  };
  return (
    <ActionDialog title={COPY.addSuppression} action={COPY.save} run={run} onClose={props.close}>
      <Text label={words('address')} required value={f().address} onInput={form.set('address')} />
      <Text label={COPY.expires} type="date" value={f().until} onInput={form.set('until')} />
    </ActionDialog>
  );
}

const yes = (on: boolean | undefined) => (on ? '✓' : NONE);

function Providers() {
  const { client } = useDesk();
  return (
    <Section<ProviderConnection>
      tab="providers"
      add={COPY.addProvider}
      ask={client.providers}
      columns={[words('name'), words('adapter_kind'), words('credential_ref'), words('enabled')]}
      title={(p) => p.name}
      cells={(p) => [valueWords(ProviderAdapterKindSchema, p.adapterKind), p.credentialRef, yes(p.enabled)]}
      dialog={(item, close) => <ProviderDialog item={item} close={close} />}
    />
  );
}

function Domains() {
  const { client } = useDesk();
  return (
    <Section<Domain>
      tab="domains"
      add={COPY.addDomain}
      ask={client.domains}
      columns={[words('domain'), words('outbound'), words('inbound')]}
      title={(d) => d.domain}
      cells={(d) => [<Status of={d.outboundVerification?.status} />, <Status of={d.inboundVerification?.status} />]}
      dialog={(item, close) => <DomainDialog item={item} close={close} />}
    />
  );
}

function Senders() {
  const { client } = useDesk();
  return (
    <Section<SenderIdentity>
      tab="senders"
      add={COPY.addSender}
      ask={(page, signal) => client.senders('', page, signal)}
      columns={[words('address'), words('display_name'), words('verified'), words('enabled')]}
      title={(s) => s.address}
      cells={(s) => [s.displayName || NONE, yes(s.verified), yes(s.enabled)]}
      dialog={(item, close) => <SenderDialog item={item} close={close} />}
    />
  );
}

function Mailboxes() {
  const { client } = useDesk();
  return (
    <Section<Mailbox>
      tab="mailboxes"
      add={COPY.addMailbox}
      ask={client.mailboxes}
      columns={[words('name'), words('addresses'), words('mailbox_class')]}
      title={(m) => m.name}
      cells={(m) => [
        m.addresses.map((address) => showAddress({ address, displayName: '' })).join(', ') || NONE,
        <Show when={m.sensitive || m.mailboxClass === MailboxClass.AGENT} fallback={valueWords(MailboxClassSchema, m.mailboxClass)}>
          <MailboxBadges of={m} />
        </Show>,
      ]}
      dialog={(item, close) => <MailboxDialog item={item} close={close} />}
    />
  );
}

function Suppressions() {
  const { client } = useDesk();
  const [address, setAddress] = createSignal('');
  return (
    <Section<SuppressionEntry>
      tab="suppressions"
      add={COPY.addSuppression}
      of={address()}
      ask={(page, signal) => client.suppressions(address(), page, signal)}
      filter={<Search label={words('address')} placeholder={words('address')} value={address()} onSearch={setAddress} />}
      columns={[words('address'), COPY.reason, words('created_at'), COPY.expires]}
      title={(s) => s.address}
      cells={(s) => [valueWords(SuppressionReasonSchema, s.reason), when(s.createdAt), when(s.expiresAt)]}
      dialog={(item, close) => <SuppressionDialog item={item} close={close} />}
    />
  );
}

const PANELS: Record<Tab, () => JSX.Element> = {
  providers: () => <Providers />,
  domains: () => <Domains />,
  senders: () => <Senders />,
  mailboxes: () => <Mailboxes />,
  suppressions: () => <Suppressions />,
};

export function Settings(props: { tab: Tab | ''; tabs: readonly Tab[]; go: (tab: Tab) => void }) {
  const tab = () => TABS.find((t) => t === props.tab && props.tabs.includes(t)) ?? props.tabs[0]!;
  return (
    <void-tabs variant="underline" prop:value={tab()} ref={on<{ value: Tab }>('void-change', (d) => props.go(d.value))}>
      <void-tabs-list>
        <For each={props.tabs}>{(t) => <void-tabs-trigger value={t}>{COPY.tabs[t]}</void-tabs-trigger>}</For>
      </void-tabs-list>
      <For each={props.tabs}>
        {(t) => (
          <void-tabs-content value={t}>
            <Show when={tab() === t}>{PANELS[t]()}</Show>
          </void-tabs-content>
        )}
      </For>
    </void-tabs>
  );
}
