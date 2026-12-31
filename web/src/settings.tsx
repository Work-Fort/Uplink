// SPDX-License-Identifier: Apache-2.0
// Connections, domains, senders, mailboxes and suppressions.
import type { JSX } from '@solidjs/web';
import { createSignal, For, Show } from 'solid-js';
import { timestampFromDate } from '@bufbuild/protobuf/wkt';
import {
  DomainVerificationStatus,
  MailboxClass,
  MailDirection,
  ProviderAdapterKind,
  ThrottleState,
  type DnsRecord,
  type Domain,
  type Mailbox,
  type OutboundLimits,
  type ProviderConnection,
  type SenderIdentity,
  type SuppressionEntry,
} from '@workfort/proto';
import type { Page, PageRequest } from './client';
import { ADAPTER, CAPABILITY, CLASS, COPY, named, NONE, SUPPRESSED, THROTTLE, VERIFICATION } from './copy';
import { on } from './events';
import { cap, createForm, enumOptions, MANY, shown } from './form';
import { readList, when } from './format';
import { InboxImport } from './inbox-import';
import { MailboxBadges, PickMailbox } from './mailboxes';
import { useDesk } from './nav';
import { createQuery } from './query';
import { TABS, TABS_IN_ROW, type Tab } from './route';
import { Sending } from './sending';
import { ActionDialog, Button, Choice, createAction, createList, Facts, Failure, ListTable, Menu, Notice, Search, State, Switch, Text, usage, type Fact, type List, type Option } from './ui';

/** A list with a button that adds to it. Choosing a row opens it. */
function Section<T extends { id: string }>(props: {
  tab: Tab;
  add: string;
  columns: readonly string[];
  ask: (page: PageRequest, signal: AbortSignal) => Promise<Page<T>>;
  of?: string;
  filter?: JSX.Element;
  title: (item: T) => string;
  cells: (item: T, reload: () => void) => readonly JSX.Element[];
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
      <ListTable list={list} label={COPY.tabs[props.tab]} empty={COPY.none} columns={props.columns}>
        {(item) => (
          <tr>
            <td>
              <Button size="sm" variant="ghost" onPress={() => setOpen({ item })}>
                {props.title(item)}
              </Button>
            </td>
            <For each={props.cells(item, list.reload)}>{(cell) => <td>{cell}</td>}</For>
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
function Deletes(props: { name: string; size?: 'sm' | 'md'; run: () => Promise<unknown>; onClose: () => void }) {
  const [asking, setAsking] = createSignal(false, { ownedWrite: true });
  const run = async () => {
    await props.run();
    props.onClose();
  };
  return (
    <>
      <Button color="error" size={props.size} label={`${COPY.delete} ${props.name}`} onPress={() => setAsking(true)}>
        {COPY.delete}
      </Button>
      <Show when={asking()}>
        <ActionDialog title={COPY.delete} action={COPY.delete} color="error" run={run} onClose={() => setAsking(false)}>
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
    >
      <Show when={(quota.answer().data?.throttleState ?? 0) > 1}>
        <Notice color="warning">{COPY.quota}</Notice>
      </Show>
      <Text label={COPY.name} required value={f().name} onInput={form.set('name')} />
      <Choice
        label={COPY.provider}
        disabled={it !== undefined}
        value={String(f().kind)}
        options={enumOptions(ADAPTER)}
        onChange={(v) => form.set('kind')(Number(v))}
      />
      <Text label={COPY.secretRef} required helper={COPY.secretHelp} value={f().ref} onInput={form.set('ref')} />
      <Text label={COPY.dailyLimit} type="number" helper={COPY.capHelp} placeholder={COPY.unlimited} value={f().daily} onInput={form.set('daily')} />
      <Text label={COPY.monthlyLimit} type="number" helper={COPY.capHelp} placeholder={COPY.unlimited} value={f().monthly} onInput={form.set('monthly')} />
      <Switch label={COPY.enabled} checked={f().enabled} onChange={form.set('enabled')} />
      <Show when={quota.answer().data}>
        {(q) => (
          <Facts
            of={[
              [COPY.status, q().throttleState ? () => <State color={q().throttleState === ThrottleState.OK ? 'success' : 'warning'}>{named(THROTTLE, q().throttleState)}</State> : ''],
              usage(COPY.sentToday, q().fortDailyUsed, q().fortDailyCap),
              usage(COPY.sentThisMonth, q().fortMonthlyUsed, q().fortMonthlyCap),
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
    status() === DomainVerificationStatus.VERIFIED ? 'success' : status() === DomainVerificationStatus.FAILED ? 'error' : 'warning';
  return <State color={color()}>{named(VERIFICATION, status())}</State>;
}

/** As one of the facts, which leave out what isn't known. */
const verified = (status: DomainVerificationStatus | undefined) => (status ? () => <Status of={status} /> : '');

function Records(props: { facts: readonly Fact[]; records: readonly DnsRecord[] }) {
  return (
    <void-section>
      <Facts of={props.facts} />
      <Show when={props.records.length > 0}>
        <h3>{COPY.dnsRecords}</h3>
        <void-table compact scrollable aria-label={COPY.dnsRecords}>
          <table>
            <thead>
              <tr>
                <For each={[COPY.type, COPY.host, COPY.value, COPY.priority, COPY.status]}>{(name) => <th>{name}</th>}</For>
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

const envelope = (d: Domain) =>
  verified(d.inboundVerification?.envelopeRoutingVerified ? DomainVerificationStatus.VERIFIED : DomainVerificationStatus.UNVERIFIED);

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
      more={props.item && <Deletes name={props.item.domain} run={() => client.deleteDomain(it!)} onClose={props.close} />}
    >
      <Show when={!props.item}>
        <Text label={COPY.domain} required value={f().domain} onInput={form.set('domain')} />
      </Show>
      <Choice label={COPY.sendingProvider} value={f().outbound} options={options(f().outbound)} onChange={form.set('outbound')} />
      <Choice label={COPY.receivingProvider} value={f().inbound} options={options(f().inbound)} onChange={form.set('inbound')} />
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
            <Records
              facts={[
                [COPY.sendingStatus, verified(d().outboundVerification?.status)],
                [COPY.lastChecked, when(d().outboundVerification?.lastCheckedAt)],
              ]}
              records={d().outboundVerification?.requiredDnsRecords ?? []}
            />
            <Records
              facts={[
                [COPY.receivingStatus, verified(d().inboundVerification?.status)],
                [COPY.envelopeCheck, envelope(d())],
                [COPY.lastChecked, when(d().inboundVerification?.lastCheckedAt)],
              ]}
              records={d().inboundVerification?.requiredDnsRecords ?? []}
            />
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
      more={it && <Deletes name={it.address} run={() => client.deleteSender(it)} onClose={props.close} />}
    >
      <Show when={!it}>
        <Choice
          label={COPY.domain}
          value={f().domain}
          options={[{ value: '', label: NONE }, ...(domains.answer().data ?? []).map((d) => ({ value: d.id, label: d.domain }))]}
          onChange={form.set('domain')}
        />
        <Text label={COPY.address} required value={f().address} onInput={form.set('address')} />
        <PickMailbox value={f().mailbox} onChange={form.set('mailbox')} />
      </Show>
      <Text label={COPY.displayName} value={f().name} onInput={form.set('name')} />
      <Text label={COPY.replyTo} value={f().replyTo} onInput={form.set('replyTo')} />
      <Switch label={COPY.enabled} checked={f().enabled} onChange={form.set('enabled')} />
    </ActionDialog>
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
      <Text label={COPY.name} required value={f().name} onInput={form.set('name')} />
      <Text label={COPY.addresses} value={f().addresses} onInput={form.set('addresses')} />
      <Choice
        label={COPY.type}
        disabled={it !== undefined}
        value={String(f().kind)}
        options={enumOptions(CLASS)}
        onChange={(v) => form.set('kind')(Number(v))}
      />
      <Show when={agent()}>
        <Text label={COPY.assignedAgent} required disabled={it !== undefined} value={f().agent} onInput={form.set('agent')} />
      </Show>
      <Show when={!agent()}>
        <Switch label={COPY.sensitive} disabled={it?.sensitive} checked={f().sensitive} onChange={form.set('sensitive')} />
      </Show>
      <Text label={COPY.dailyLimit} type="number" placeholder={COPY.unlimited} value={f().daily} onInput={form.set('daily')} />
      <Text label={COPY.hourlyLimit} type="number" placeholder={COPY.unlimited} value={f().hourly} onInput={form.set('hourly')} />
      <Text label={COPY.maxRecipients} type="number" placeholder={COPY.unlimited} value={f().each} onInput={form.set('each')} />
      <Text label={COPY.allowedRecipients} value={f().recipients} onInput={form.set('recipients')} />
      <Text label={COPY.allowedDomains} value={f().domains} onInput={form.set('domains')} />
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
        <Facts of={[[COPY.reason, named(SUPPRESSED, it.reason)], [COPY.expires, it.expiresAt ? when(it.expiresAt) : COPY.none]]} />
      </ActionDialog>
    );
  }
  const run = () => {
    const { address, until } = form.now();
    return client.createSuppression({ address, expiresAt: until ? timestampFromDate(new Date(`${until}T00:00:00`)) : undefined });
  };
  return (
    <ActionDialog title={COPY.addSuppression} action={COPY.save} run={run} onClose={props.close}>
      <Text label={COPY.address} required value={f().address} onInput={form.set('address')} />
      <Text label={COPY.expires} type="date" value={f().until} onInput={form.set('until')} />
    </ActionDialog>
  );
}

const yes = (on: boolean | undefined) => (on ? COPY.yes : COPY.no);

function Providers() {
  const { client } = useDesk();
  return (
    <Section<ProviderConnection>
      tab="providers"
      add={COPY.addProvider}
      ask={client.providers}
      columns={[COPY.name, COPY.provider, COPY.secretRef, COPY.capabilities, COPY.enabled, COPY.actions]}
      title={(p) => p.name}
      cells={(p, reload) => [
        named(ADAPTER, p.adapterKind),
        p.credentialRef,
        p.capabilities.map((c) => named(CAPABILITY, c)).join(', ') || COPY.none,
        yes(p.enabled),
        <void-actions>
          <Show when={p.adapterKind === ProviderAdapterKind.IMAP_SMTP}>
            <InboxImport of={p} />
          </Show>
          <Deletes name={p.name} size="sm" run={() => client.deleteProvider(p)} onClose={reload} />
        </void-actions>,
      ]}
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
      columns={[COPY.domain, COPY.sendingStatus, COPY.receivingStatus]}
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
      columns={[COPY.address, COPY.displayName, COPY.verified, COPY.enabled]}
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
      columns={[COPY.name, COPY.type, COPY.addresses]}
      title={(m) => m.name}
      cells={(m) => [
        <void-cluster>
          <Show when={m.mailboxClass !== MailboxClass.AGENT}>{named(CLASS, m.mailboxClass)}</Show>
          <MailboxBadges of={m} />
        </void-cluster>,
        m.addresses.join(', ') || COPY.none,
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
      filter={<Search label={COPY.address} placeholder={COPY.address} value={address()} onSearch={setAddress} />}
      columns={[COPY.address, COPY.reason, COPY.added, COPY.expires]}
      title={(s) => s.address}
      cells={(s) => [named(SUPPRESSED, s.reason), when(s.createdAt), s.expiresAt ? when(s.expiresAt) : COPY.none]}
      dialog={(item, close) => <SuppressionDialog item={item} close={close} />}
    />
  );
}

const PANELS: Record<Tab, (sending: string) => JSX.Element> = {
  providers: () => <Providers />,
  domains: () => <Domains />,
  senders: () => <Senders />,
  mailboxes: () => <Mailboxes />,
  suppressions: () => <Suppressions />,
  sending: (mailbox) => <Sending mailbox={mailbox} />,
};

export function Settings(props: {
  tab: Tab | '';
  tabs: readonly Tab[];
  /** A mailbox that the caller may let an agent send from, for that tab to start with. */
  sending: string;
  go: (tab: Tab) => void;
}) {
  const tab = () => TABS.find((t) => t === props.tab && props.tabs.includes(t)) ?? props.tabs[0]!;
  const row = () => props.tabs.slice(0, TABS_IN_ROW);
  const more = () => props.tabs.slice(TABS_IN_ROW);
  const wide = (el: HTMLElement) => {
    el.style.gridColumn = '1 / -1';
    el.style.minWidth = '0';
  };
  // The list of tabs may hold only tabs, so the menu is next to it, on the same line.
  return (
    <div
      ref={(el: HTMLElement) => {
        el.style.display = 'grid';
        el.style.gridTemplateColumns = 'minmax(0, max-content) auto 1fr';
        el.style.alignItems = 'center';
        el.style.gap = 'var(--void-gap-inside) var(--void-space-2)';
      }}
    >
      <void-tabs
        variant="underline"
        prop:value={row().includes(tab()) ? tab() : ''}
        ref={(el: HTMLElement) => {
          el.style.display = 'contents';
          on<{ value: Tab }>('void-change', (d) => props.go(d.value))(el);
        }}
      >
        <void-tabs-list>
          <For each={row()}>{(t) => <void-tabs-trigger value={t}>{COPY.tabs[t]}</void-tabs-trigger>}</For>
        </void-tabs-list>
        <For each={row()}>
          {(t) => (
            <void-tabs-content value={t} ref={wide}>
              <Show when={tab() === t}>{PANELS[t](props.sending)}</Show>
            </void-tabs-content>
          )}
        </For>
      </void-tabs>
      <div
        ref={(el: HTMLElement) => {
          el.style.gridArea = '1 / 2';
        }}
      >
        <Menu label={COPY.moreSettings} current={tab()} items={more().map((t) => ({ value: t, label: COPY.tabs[t], run: () => props.go(t) }))} />
      </div>
      <Show when={more().find((t) => t === tab())} keyed>
        {(t: Tab) => (
          <section aria-label={COPY.tabs[t]} ref={wide}>
            {PANELS[t](props.sending)}
          </section>
        )}
      </Show>
    </div>
  );
}
