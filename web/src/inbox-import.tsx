// SPDX-License-Identifier: Apache-2.0
// A person's decision that the whole inbox of an account goes to one mailbox.
import { createSignal, Show } from 'solid-js';
import {
  InboxImportMode as Mode,
  InboxImportProtocol,
  InboxImportState,
  type InboxImportBinding,
  type InboxImportSource,
  type ProviderConnection,
} from '@workfort/proto';
import { APIError } from './client';
import { COPY, IMPORT_MODE, named, NONE } from './copy';
import { createForm } from './form';
import { inLine, showActor } from './format';
import { PickMailbox } from './mailboxes';
import { useDesk } from './nav';
import { createQuery } from './query';
import { ActionDialog, Badge, Button, Choice, Facts, Loading, Trouble, type Option } from './ui';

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
  const [shown, setShown] = createSignal(false, { ownedWrite: true });
  const form = createForm({ mailbox: '', mode: Mode.NEW_ONLY });
  const f = form.values;
  const open = () => {
    form.set('mailbox')('');
    form.set('mode')(Mode.NEW_ONLY);
    setShown(true);
    reload();
  };
  const close = () => {
    setShown(false);
    reload();
  };
  return (
    <>
      <Show when={now()}>{(b) => <Badge color="success">{`${COPY.importingInto} ${target(b())}`}</Badge>}</Show>
      <Button size="sm" label={`${COPY.inboxImport}: ${connection.name}`} onPress={open}>
        {COPY.inboxImport}
      </Button>
      <Show when={shown()}>
        <ActionDialog
          title={`${COPY.inboxImport}: ${connection.name}`}
          // One that is off can't start an import, but it can have one that has to stop.
          action={connection.enabled ? COPY.importStart : undefined}
          disabled={!f().mailbox || !answer().data}
          run={() => {
            const { mailbox, mode } = form.now();
            return client.setInboxImport(connection.id, { mailboxId: mailbox, importMode: mode });
          }}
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
            <p>{COPY.importNote}</p>
          </Show>
        </ActionDialog>
      </Show>
    </>
  );
}
