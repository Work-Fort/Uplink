// SPDX-License-Identifier: Apache-2.0
// Mail that couldn't be routed. It is untrusted, and is shown as plain text alone.
import { createSignal, For, Show } from 'solid-js';
import { QuarantineReason, ReprocessOutcome, type QuarantinedItem } from '@workfort/proto';
import { PlainText } from './body';
import { createKeys } from './client';
import { COPY, named, NONE, QUARANTINED } from './copy';
import { inLine, showAddress, showAddresses, size, when } from './format';
import { Icon } from './icons';
import { Pane, Sheet } from './layout';
import { PickMailbox, readable } from './mailboxes';
import { Link, useDesk } from './nav';
import { createQuery } from './query';
import { place } from './route';
import { ActionDialog, Badge, Button, createAction, createList, Facts, Failure, ListTable, Loading, Menu, Trouble, useChanges } from './ui';

const reason = (i: QuarantinedItem) => named(QUARANTINED, i.reason);
const subject = (i: QuarantinedItem) => inLine(i.subject).trim() || NONE;

/** Routes an item again, and says what came of it. */
function createReprocess() {
  const desk = useDesk();
  const action = createAction();
  let keyFor = createKeys();
  return {
    busy: action.busy,
    error: action.error,
    /** Whether the item is gone from here. */
    async run(item: QuarantinedItem): Promise<boolean> {
      let routed = false;
      const done = await action.run(async () => {
        const outcome = await desk.client.reprocess(item, keyFor(`${item.id} ${item.revision}`));
        // It was answered, so the next try is a new request.
        keyFor = createKeys();
        routed = outcome === ReprocessOutcome.REPROCESSED;
        desk.toast(routed ? COPY.routed : outcome === ReprocessOutcome.REJECTED ? COPY.rejected : COPY.unroutable);
      });
      return done && routed;
    },
  };
}

function Discards(props: { item: QuarantinedItem; onDone: () => void; onClose: () => void }) {
  const desk = useDesk();
  return (
    <ActionDialog
      title={COPY.discard}
      action={COPY.discard}
      color="error"
      run={() => desk.client.discard(props.item)}
      onDone={props.onDone}
      onClose={props.onClose}
    >
      <Facts
        of={[
          [COPY.subject, subject(props.item)],
          [COPY.from, showAddress(props.item.from)],
          [COPY.received, when(props.item.receivedAt)],
          [COPY.reason, reason(props.item)],
          [COPY.size, size(props.item.sizeBytes)],
        ]}
      />
    </ActionDialog>
  );
}

function Releases(props: { item: QuarantinedItem; onDone: () => void; onClose: () => void }) {
  const desk = useDesk();
  const [mailbox, setMailbox] = createSignal('', { ownedWrite: true });
  const keyFor = createKeys();
  const run = async () => {
    const [item, to] = [props.item, mailbox()];
    const outcome = await desk.client.reprocess(item, keyFor(`${item.id} ${item.revision} ${to}`), to);
    desk.toast(outcome === ReprocessOutcome.REPROCESSED ? COPY.quarantineReleased : COPY.rejected);
  };
  return (
    <ActionDialog title={COPY.releaseTitle} action={COPY.release} disabled={!mailbox()} run={run} onDone={props.onDone} onClose={props.onClose}>
      <PickMailbox label={COPY.importTargetMailbox} value={mailbox()} onChange={setMailbox} only={readable} />
    </ActionDialog>
  );
}

export function Quarantine() {
  const desk = useDesk();
  const list = createList(
    () => 'quarantine',
    (page, signal) => desk.client.quarantine(page, signal),
  );
  useChanges(list.reload);
  const [discarding, setDiscarding] = createSignal<QuarantinedItem | undefined>(undefined, { ownedWrite: true });
  const again = createReprocess();
  const reprocess = async (item: QuarantinedItem) => {
    await again.run(item);
    list.reload();
  };
  const at = (i: QuarantinedItem) => place('quarantine', { item: i.id });
  return (
    <Pane title={COPY.nav.quarantine} padded>
      <Failure error={again.error()} />
      <ListTable
        list={list}
        label={COPY.nav.quarantine}
        empty={COPY.emptyQuarantine}
        columns={[COPY.subject, COPY.from, COPY.received, COPY.reason, COPY.actions]}
      >
        {(i) => (
          <tr>
            <td>
              <Link to={at(i)}>{subject(i)}</Link>
            </td>
            <td>{showAddress(i.from)}</td>
            <td>{when(i.receivedAt)}</td>
            <td>
              <Badge color="warning">{reason(i)}</Badge>
            </td>
            <td>
              <void-actions>
                <Button size="sm" onPress={() => desk.go(at(i))}>
                  {COPY.inspect}
                </Button>
                <Button size="sm" disabled={again.busy()} onPress={() => void reprocess(i)}>
                  {COPY.reprocess}
                </Button>
                <Button size="sm" color="error" disabled={again.busy()} onPress={() => setDiscarding(i)}>
                  {COPY.discard}
                </Button>
              </void-actions>
            </td>
          </tr>
        )}
      </ListTable>
      <Show when={discarding()}>
        {(item) => (
          <Discards
            item={item()}
            onDone={() => {
              setDiscarding(undefined);
              list.reload();
            }}
            onClose={() => setDiscarding(undefined)}
          />
        )}
      </Show>
    </Pane>
  );
}

/** One message, for deciding what to do with it. */
export function Quarantined(props: { id: string }) {
  const desk = useDesk();
  const { answer, reload } = createQuery(
    () => props.id,
    (id, signal) => desk.client.quarantined(id, signal),
  );
  const [asking, setAsking] = createSignal<'release' | 'discard' | undefined>(undefined, { ownedWrite: true });
  const again = createReprocess();
  const ask = (what: 'release' | 'discard') => () => setAsking(what);
  const close = () => setAsking(undefined);
  const gone = () => {
    desk.close();
    desk.changed();
  };
  const reprocess = async (item: QuarantinedItem) => {
    if (await again.run(item)) return gone();
    if (!again.error()) reload();
  };
  const bar = () => (
    <Show when={answer().data?.item}>
      {(item) => (
        <void-actions>
          <Button
            variant="filled"
            // Nothing was kept of one over a limit.
            disabled={again.busy() || item().reason === QuarantineReason.SIZE_OR_MIME_LIMIT}
            onPress={ask('release')}
          >
            <Icon name="inbox" />
            {COPY.release}
          </Button>
          <Show when={!desk.phone()}>
            <Button disabled={again.busy()} onPress={() => void reprocess(item())}>
              {COPY.reprocess}
            </Button>
          </Show>
          <Menu
            label={COPY.moreActions}
            items={[
              // A phone has no room for it in the bar.
              ...(desk.phone() ? [{ value: 'reprocess', label: COPY.reprocess, disabled: again.busy(), run: () => void reprocess(item()) }] : []),
              { value: 'discard', label: COPY.discard, disabled: again.busy(), destructive: true, run: ask('discard') },
            ]}
          />
        </void-actions>
      )}
    </Show>
  );
  return (
    <Sheet kind="reading" label={COPY.message} bar={bar()} onClose={desk.close}>
      <div class="up-message">
        <Trouble answer={answer()} reload={reload} />
        <Show when={!answer().data && answer().loading}>
          <Loading />
        </Show>
        <Failure error={again.error()} />
        <Show when={answer().data?.item}>
          {(item) => {
            const message = () => answer().data!;
            return (
              <>
                <h2>{subject(item())}</h2>
                <void-cluster>
                  <Badge color="warning">{reason(item())}</Badge>
                </void-cluster>
                <Facts
                  of={[
                    [COPY.from, showAddress(item().from)],
                    [COPY.to, showAddresses(item().to)],
                    [COPY.cc, showAddresses(message().cc)],
                    [COPY.claimed, message().claimedRecipients.map(inLine).join(', ')],
                    [COPY.received, when(item().receivedAt)],
                    [COPY.size, size(item().sizeBytes)],
                    [COPY.expires, when(item().retentionExpiresAt)],
                  ]}
                />
                <Show when={message().bodyText}>
                  <PlainText text={message().bodyText} />
                  <span data-void-type="caption">{COPY.plainText}</span>
                </Show>
                <Show when={message().attachments.length > 0}>
                  <section class="up-files" aria-label={COPY.attachments}>
                    <For each={message().attachments}>
                      {(file) => (
                        <div class="up-file">
                          <span class="up-tile">
                            <Icon name="file" size={20} />
                          </span>
                          <div class="up-lines">
                            <span class="up-filename" title={inLine(file.filename)}>
                              {inLine(file.filename)}
                            </span>
                            <span data-void-type="caption">{size(file.sizeBytes)}</span>
                          </div>
                        </div>
                      )}
                    </For>
                  </section>
                </Show>
                <Show when={asking() === 'release'}>
                  <Releases item={item()} onDone={gone} onClose={close} />
                </Show>
                <Show when={asking() === 'discard'}>
                  <Discards item={item()} onDone={gone} onClose={close} />
                </Show>
              </>
            );
          }}
        </Show>
      </div>
    </Sheet>
  );
}
