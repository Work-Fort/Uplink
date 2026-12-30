// SPDX-License-Identifier: Apache-2.0
// A person's decision that the whole inbox of an account goes to one mailbox.
import { createSignal, For, Show } from 'solid-js';
import {
  InboxImportMode as Mode,
  InboxImportProtocol,
  InboxImportReaderKind as ReaderKind,
  InboxImportState,
  type InboxImportBinding,
  type InboxImportReader,
  type InboxImportSource,
  type Mailbox,
  type PreviewInboxImportResponse,
  type ProviderConnection,
} from '@workfort/proto';
import { APIError } from './client';
import { COPY, IMPORT_MODE, named, NONE, READER } from './copy';
import { on } from './events';
import { createForm, MANY } from './form';
import { inLine, showActor } from './format';
import { MailboxBadges, PickMailbox } from './mailboxes';
import { useDesk } from './nav';
import { createQuery } from './query';
import { ActionDialog, Badge, Button, Choice, createAction, Facts, Failure, Loading, Notice, Trouble, type Option } from './ui';

/** The one that a new import starts with is first. */
const MODES: Option[] = [Mode.NEW_ONLY, Mode.INCLUDE_EXISTING].map((v) => ({ value: String(v), label: named(IMPORT_MODE, v) }));

const active = (b: InboxImportBinding | undefined): b is InboxImportBinding => b?.state === InboxImportState.ACTIVE;
const refused = (err: unknown, ...statuses: number[]): boolean => err instanceof APIError && statuses.includes(err.status);

function sourceFacts(s: InboxImportSource | undefined): (readonly [string, string])[] {
  if (!s) return [];
  const host = s.host.includes(':') ? `[${s.host}]` : s.host;
  const protocol = s.protocol === InboxImportProtocol.UNSPECIFIED ? '' : InboxImportProtocol[s.protocol];
  return [
    [COPY.importSource, [protocol, `${host}:${s.port}`, inLine(s.username)].filter(Boolean).join(' · ')],
    [COPY.importFolder, s.protocol === InboxImportProtocol.IMAP ? inLine(s.folder) : ''],
  ];
}

/** The name is only for show, so what the rules call the reader is there too. */
function readerName(r: InboxImportReader): string {
  const id = inLine(r.principal.replace(/^(?:user|agent|group|team):/, ''));
  const name = inLine(r.displayName);
  return name && name !== id ? `${name} (${id})` : id;
}

interface Reviewed {
  preview: PreviewInboxImportResponse;
  mailbox: Mailbox;
}

/** What an import would do now, with the first of the readers. */
function useReview(connection: string) {
  const { client } = useDesk();
  return async (mailboxId: string, importMode: Mode): Promise<Reviewed> => {
    const preview = await client.previewInboxImport(connection, { mailboxId, importMode, readersPageSize: MANY });
    // After the preview: if the mailbox changed in between, the import is refused.
    return { preview, mailbox: await client.mailbox(mailboxId) };
  };
}

function Readers(props: { preview: PreviewInboxImportResponse; readers: readonly InboxImportReader[]; more: boolean; busy: boolean; onMore: () => void }) {
  const total = () => props.preview.effectiveReadersTotal;
  return (
    <void-section>
      <h3>{total() === undefined ? COPY.importReaders : `${COPY.importReaders} (${total()!.toLocaleString()})`}</h3>
      <Show when={props.readers.length > 0} fallback={<Show when={total() === 0}>{<p>{COPY.importReadersNone}</p>}</Show>}>
        <void-scroll-area max-height="16rem">
          <void-list dividers aria-label={COPY.importReaders}>
            <For each={props.readers}>
              {(r) => (
                <void-list-item>
                  <Badge color={r.kind === ReaderKind.USER ? 'default' : r.kind === ReaderKind.EVERYONE ? 'warning' : 'info'}>{named(READER, r.kind)}</Badge>{' '}
                  {r.kind === ReaderKind.EVERYONE ? '' : readerName(r)}
                </void-list-item>
              )}
            </For>
          </void-list>
        </void-scroll-area>
      </Show>
      <Show when={props.more}>
        <void-actions>
          <Button size="sm" disabled={props.busy} onPress={props.onMore}>
            {COPY.importReadersMore}
          </Button>
        </void-actions>
      </Show>
    </void-section>
  );
}

/** Shows all that a person agrees to, and starts exactly that. */
function Consent(props: { connection: string; first: Reviewed; onStarted: () => void; onClose: () => void }) {
  const { client } = useDesk();
  const review = useReview(props.connection);
  let now = { ...props.first, readers: props.first.preview.effectiveReaders, next: props.first.preview.nextReadersPageToken };
  const [shown, setShown] = createSignal(now, { ownedWrite: true });
  const [sure, setSure] = createSignal(false, { ownedWrite: true });
  const [stale, setStale] = createSignal(false, { ownedWrite: true });
  const reading = createAction();
  let started = false;

  const show = (next: typeof now) => setShown((now = next));
  const outdated = () => {
    setSure(false);
    setStale(true);
  };
  const refresh = () =>
    void reading.run(async () => {
      const next = await review(now.preview.mailboxId, now.preview.importMode);
      show({ ...next, readers: next.preview.effectiveReaders, next: next.preview.nextReadersPageToken });
      setSure(false);
      setStale(false);
    });
  const more = () =>
    void reading.run(async () => {
      const { mailboxId, importMode, consentDigest } = now.preview;
      try {
        const page = await client.previewInboxImport(props.connection, { mailboxId, importMode, readersPageSize: MANY, readersPageToken: now.next });
        if (page.consentDigest !== consentDigest) return outdated();
        show({ ...now, readers: [...now.readers, ...page.effectiveReaders], next: page.nextReadersPageToken });
      } catch (err) {
        // The place in the list ends with any change of what the preview says.
        if (!refused(err, 400, 409)) throw err;
        outdated();
      }
    });
  const run = async () => {
    const p = now.preview;
    try {
      await client.setInboxImport(props.connection, {
        mailboxId: p.mailboxId,
        importMode: p.importMode,
        expectedConnectionRevision: p.connectionRevision,
        expectedMailboxRevision: p.mailboxRevision,
        expectedBindingRevision: p.existingBinding?.revision,
        expectedAccountFingerprint: p.source?.accountFingerprint ?? '',
        expectedConsentDigest: p.consentDigest,
        confirm: true,
        acknowledgesWholeInbox: true,
      });
      started = true;
    } catch (err) {
      if (!refused(err, 409)) throw err;
      outdated();
    }
  };
  const p = () => shown().preview;
  return (
    <ActionDialog
      title={COPY.importReview}
      action={COPY.importStart}
      disabled={!sure() || stale() || reading.busy()}
      run={run}
      onDone={() => started && props.onStarted()}
      onClose={props.onClose}
    >
      <Facts
        of={[
          ...sourceFacts(p().source),
          [COPY.importTargetMailbox, inLine(p().mailboxName) || p().mailboxId],
          [COPY.importMode, named(IMPORT_MODE, p().importMode)],
        ]}
      />
      <void-actions>
        <MailboxBadges of={shown().mailbox} />
      </void-actions>
      <Notice color="warning">{COPY.importScopeNotice}</Notice>
      <Show when={active(p().existingBinding) && p().importMode === Mode.NEW_ONLY}>
        <Notice color="warning">{COPY.importReplaceNewOnlyNotice}</Notice>
      </Show>
      <Readers preview={p()} readers={shown().readers} more={shown().next !== '' && !stale()} busy={reading.busy()} onMore={more} />
      <Show when={stale()}>
        <Notice
          color="warning"
          action={
            <Button size="sm" disabled={reading.busy()} onPress={refresh}>
              {COPY.importRefresh}
            </Button>
          }
        >
          {COPY.importStale}
        </Notice>
      </Show>
      <Failure error={reading.error()} />
      <void-checkbox
        prop:checked={sure()}
        prop:disabled={stale() || reading.busy()}
        ref={on<{ checked: boolean }>('void-change', (d) => setSure(d.checked))}
      >
        {COPY.importConsentCheck}
      </void-checkbox>
    </ActionDialog>
  );
}

/** Asks again, then ends an import for good. */
function Stops(props: { of: InboxImportBinding; onDone: () => void }) {
  const { client } = useDesk();
  const [asking, setAsking] = createSignal(false, { ownedWrite: true });
  const run = async () => {
    const connection = props.of.connectionId;
    try {
      await client.revokeInboxImport(connection, { expectedRevision: props.of.revision });
    } catch (err) {
      if (!refused(err, 409)) throw err;
      // Somebody replaced or stopped it. Nothing is to come from this account all the same.
      const { binding } = await client.getInboxImport(connection);
      if (active(binding)) await client.revokeInboxImport(connection, { expectedRevision: binding.revision });
    }
  };
  return (
    <>
      <Button color="error" onPress={() => setAsking(true)}>
        {COPY.importStop}
      </Button>
      <Show when={asking()}>
        <ActionDialog
          title={COPY.importStop}
          action={COPY.importStop}
          color="error"
          run={run}
          onDone={() => {
            setAsking(false);
            props.onDone();
          }}
          onClose={() => setAsking(false)}
        >
          <p>{COPY.importStopConfirm}</p>
        </ActionDialog>
      </Show>
    </>
  );
}

const target = (b: InboxImportBinding): string => inLine(b.mailboxName) || b.mailboxId || NONE;

/** The import of one connection: what it does now, and a button to change that. */
export function InboxImport(props: { of: ProviderConnection }) {
  const { client } = useDesk();
  const connection = props.of;
  const { answer, reload } = createQuery(
    () => connection.id,
    (id, signal) => client.getInboxImport(id, signal),
  );
  const now = () => {
    const binding = answer().data?.binding;
    return active(binding) ? binding : undefined;
  };
  const review = useReview(connection.id);
  const [step, setStep] = createSignal<'' | 'choose' | Reviewed>('', { ownedWrite: true });
  const form = createForm({ mailbox: '', mode: Mode.NEW_ONLY });
  const f = form.values;
  let reviewed: Reviewed | undefined;
  const open = () => {
    form.set('mailbox')('');
    form.set('mode')(Mode.NEW_ONLY);
    setStep('choose');
    reload();
  };
  const close = () => {
    setStep('');
    reload();
  };
  const consent = () => {
    const at = step();
    return typeof at === 'object' ? at : undefined;
  };
  return (
    <>
      <Show when={now()}>{(b) => <Badge color="success">{`${COPY.importingInto} ${target(b())}`}</Badge>}</Show>
      <Button size="sm" label={`${COPY.inboxImport}: ${connection.name}`} onPress={open}>
        {COPY.inboxImport}
      </Button>
      <Show when={step() === 'choose'}>
        <ActionDialog
          title={`${COPY.inboxImport}: ${connection.name}`}
          // One that is off can't start an import, but it can have one that has to stop.
          action={connection.enabled ? COPY.importReview : undefined}
          disabled={!f().mailbox || !answer().data}
          run={async () => {
            const { mailbox, mode } = form.now();
            reviewed = await review(mailbox, mode);
          }}
          onDone={() => setStep(() => reviewed!)}
          onClose={close}
          more={<Show when={now()}>{(b) => <Stops of={b()} onDone={reload} />}</Show>}
        >
          <Trouble answer={answer()} reload={reload} />
          <Show when={!answer().data && answer().loading}>
            <Loading />
          </Show>
          <Show when={now()}>
            {(b) => (
              <Facts
                of={[
                  ...sourceFacts(b().source),
                  [COPY.importingInto, target(b())],
                  [COPY.importMode, named(IMPORT_MODE, b().importMode)],
                  [COPY.authorizedBy, showActor(b().authorizedBy)],
                ]}
              />
            )}
          </Show>
          <Show when={connection.enabled} fallback={<Facts of={[[COPY.enabled, COPY.no]]} />}>
            <PickMailbox label={COPY.importTargetMailbox} value={f().mailbox} onChange={form.set('mailbox')} />
            <Choice label={COPY.importMode} value={String(f().mode)} options={MODES} onChange={(v) => form.set('mode')(Number(v))} />
          </Show>
        </ActionDialog>
      </Show>
      <Show when={consent()} keyed>
        {(first: Reviewed) => <Consent connection={connection.id} first={first} onStarted={close} onClose={close} />}
      </Show>
    </>
  );
}
