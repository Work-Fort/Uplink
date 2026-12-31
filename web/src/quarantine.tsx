// SPDX-License-Identifier: Apache-2.0
// Mail that couldn't be routed. Only its metadata is known here.
import { createSignal, Show } from 'solid-js';
import { ReprocessOutcome, type QuarantinedItem } from '@workfort/proto';
import { createKeys } from './client';
import { COPY, named, QUARANTINED } from './copy';
import { size, when } from './format';
import { Pane } from './layout';
import { useDesk } from './nav';
import { ActionDialog, Badge, Button, createAction, createList, Facts, Failure, ListTable } from './ui';

export function Quarantine() {
  const desk = useDesk();
  const list = createList(
    () => 'quarantine',
    (page, signal) => desk.client.quarantine(page, signal),
  );
  const [discarding, setDiscarding] = createSignal<QuarantinedItem | undefined>(undefined, { ownedWrite: true });
  const action = createAction();
  let keyFor = createKeys();
  const reprocess = async (item: QuarantinedItem) => {
    await action.run(async () => {
      const outcome = await desk.client.reprocess(item, keyFor(`${item.id} ${item.revision}`));
      // It was answered, so the next try is a new request.
      keyFor = createKeys();
      desk.toast(
        outcome === ReprocessOutcome.REPROCESSED ? COPY.routed : outcome === ReprocessOutcome.REJECTED ? COPY.rejected : COPY.unroutable,
      );
    });
    list.reload();
  };
  const reason = (i: QuarantinedItem) => named(QUARANTINED, i.reason);
  return (
    <Pane title={COPY.nav.quarantine} padded>
      <Failure error={action.error()} />
      <ListTable
        list={list}
        label={COPY.nav.quarantine}
        empty={COPY.emptyQuarantine}
        columns={[COPY.received, COPY.reason, COPY.size, COPY.claimed, COPY.expires, COPY.actions]}
      >
        {(i) => (
          <tr>
            <td>{when(i.receivedAt)}</td>
            <td>
              <Badge color="warning">{reason(i)}</Badge>
            </td>
            <td>{size(i.sizeBytes)}</td>
            <td>{i.claimedRecipientsCount}</td>
            <td>{when(i.retentionExpiresAt)}</td>
            <td>
              <void-actions>
                <Button size="sm" disabled={action.busy()} onPress={() => void reprocess(i)}>
                  {COPY.reprocess}
                </Button>
                <Button size="sm" color="error" disabled={action.busy()} onPress={() => setDiscarding(i)}>
                  {COPY.discard}
                </Button>
              </void-actions>
            </td>
          </tr>
        )}
      </ListTable>
      <Show when={discarding()}>
        {(item) => (
          <ActionDialog
            title={COPY.discard}
            action={COPY.discard}
            color="error"
            run={async () => {
              await desk.client.discard(item());
              list.reload();
            }}
            onClose={() => setDiscarding(undefined)}
          >
            <Facts
              of={[
                [COPY.received, when(item().receivedAt)],
                [COPY.reason, reason(item())],
                [COPY.size, size(item().sizeBytes)],
              ]}
            />
          </ActionDialog>
        )}
      </Show>
    </Pane>
  );
}
