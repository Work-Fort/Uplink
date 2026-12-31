// SPDX-License-Identifier: Apache-2.0
// The folders of a mailbox, and one message.
import { createSignal, Show } from 'solid-js';
import {
  DeliveryFolder,
  InboundDeliveryProvenance,
  InboxImportProtocol,
  MailboxEventKind as Kind,
  MailDirection,
  SubmissionFailureReason,
  SubmissionRecipientState,
  SubmissionState,
  type Delivery,
  type DeliverySummary,
  type UplinkSubmission as Submission,
} from '@workfort/proto';
import { Body } from './body';
import { APIError, type PageRequest } from './client';
import { CHECK, COPY, FAILURE, named, NONE, RECIPIENT, SUBMISSION } from './copy';
import { Answering } from './drafts';
import { Files } from './files';
import { inLine, showActor, showAddresses, showName, when } from './format';
import { Icon, type IconName } from './icons';
import { Pane, Sheet } from './layout';
import { useDesk } from './nav';
import { createQuery } from './query';
import { place, type View } from './route';
import { Avatar, MailList, MailRow, Time } from './rows';
import { Badge, Button, Choice, createAction, createList, Facts, Failure, ListTable, Loading, Menu, Search, Segments, State, Trouble, useChanges, useLive, type Color, type MenuItem } from './ui';

export const FOLDERS = {
  inbox: DeliveryFolder.INBOX,
  sent: DeliveryFolder.SENT,
  archive: DeliveryFolder.ARCHIVE,
  trash: DeliveryFolder.TRASH,
} satisfies Partial<Record<View, DeliveryFolder>>;
export type FolderView = keyof typeof FOLDERS;

const COLORS: Partial<Record<SubmissionState, Color>> = {
  [SubmissionState.DELIVERED]: 'success',
  [SubmissionState.DEFERRED]: 'warning',
  [SubmissionState.PARTIALLY_FAILED]: 'warning',
  [SubmissionState.REVOKED_BEFORE_DISPATCH]: 'error',
  [SubmissionState.FAILED_PERMANENT]: 'error',
};

const RECIPIENT_COLORS: Partial<Record<SubmissionRecipientState, Color>> = {
  [SubmissionRecipientState.DELIVERED]: 'success',
  [SubmissionRecipientState.DEFERRED]: 'warning',
  [SubmissionRecipientState.BOUNCED]: 'error',
  [SubmissionRecipientState.COMPLAINED]: 'error',
  [SubmissionRecipientState.SUPPRESSED]: 'error',
  [SubmissionRecipientState.FAILED_PERMANENT]: 'error',
};

function StateBadge(props: { state: SubmissionState }) {
  return <State color={COLORS[props.state] ?? 'info'}>{named(SUBMISSION, props.state)}</State>;
}

/**
 * How a message was allowed to go out. What an agent sent by itself is never shown as
 * approved. Without either there is nothing to say: people send their own drafts.
 */
function Provenance(props: { of: Submission }) {
  return (
    <Show when={props.of.agentAuthorization} fallback={<Show when={props.of.approvedBy?.kind === 'user'}>{<Badge>{COPY.approvedByHuman}</Badge>}</Show>}>
      <Badge color="info">{COPY.underRule}</Badge>
    </Show>
  );
}

/** The state, how it was allowed, and why it failed. */
function Badges(props: { of: Submission }) {
  const why = () => {
    const reasons = [props.of.failureReason, ...props.of.recipients.map((r) => r.failureReason)];
    return FAILURE[reasons.find((r) => FAILURE[r]) ?? SubmissionFailureReason.UNSPECIFIED];
  };
  return (
    <void-cluster>
      <StateBadge state={props.of.state} />
      <Provenance of={props.of} />
      <Show when={why()}>
        <Badge color="error">{why()!}</Badge>
      </Show>
    </void-cluster>
  );
}

/** It came with a whole inbox: nothing proves that it was sent to this mailbox. */
const imported = (d: Delivery | DeliverySummary): boolean => d.inboundProvenance === InboundDeliveryProvenance.INBOX_IMPORT;

const STATES = Object.entries(SUBMISSION).map(([value, label]) => ({ value, label }));
const MOST = 3;

/** What was sent and what became of it, also of mail that no provider has taken yet. */
function Submissions(props: { mailbox: string }) {
  const desk = useDesk();
  const [state, setState] = createSignal(SubmissionState.UNSPECIFIED);
  const list = createList(
    () => JSON.stringify([props.mailbox, state()]),
    (page, signal) => desk.client.submissions(props.mailbox, state(), page, signal),
    5,
  );
  useLive([Kind.SUBMISSION_CREATED, Kind.SUBMISSION_UPDATED], list.reload);
  useChanges(list.reload);
  const some = () => state() !== SubmissionState.UNSPECIFIED || (list.answer().data?.items.length ?? 0) > 0;
  const recipients = (s: Submission) => {
    const more = s.recipients.length - MOST;
    return s.recipients.slice(0, MOST).map((r) => r.address).join(', ') + (more > 0 ? ` +${more}` : '');
  };
  return (
    <Show when={some()}>
      <section class="up-submissions" aria-label={COPY.status}>
        <Choice
          label={COPY.status}
          value={String(state())}
          options={[{ value: '0', label: COPY.allStatuses }, ...STATES]}
          onChange={(v) => setState(Number(v) as SubmissionState)}
        />
        <ListTable list={list} label={COPY.status} empty={COPY.emptyFolder} columns={[COPY.recipients, COPY.status, COPY.date]}>
          {(s) => (
            <tr>
              <td>{recipients(s)}</td>
              <td>
                <Badges of={s} />
              </td>
              <td>{when(s.createdAt)}</td>
            </tr>
          )}
        </ListTable>
      </section>
    </Show>
  );
}

const FILTERS = [
  { value: 'all', label: COPY.all },
  { value: 'unread', label: COPY.unread },
  { value: 'starred', label: COPY.starred },
];
const STARRED_PAGE = 100;
const STARRED_PAGES = 5;

export function Folder(props: { mailbox: string; view: FolderView }) {
  const desk = useDesk();
  const [q, setQ] = createSignal('');
  const [filter, setFilter] = createSignal('all');
  /** The service doesn't filter by star, so this reads on until some are found, or for a while. */
  const starred = async (page: PageRequest, signal: AbortSignal) => {
    const items: DeliverySummary[] = [];
    let next = page.token;
    for (let n = 0; n < STARRED_PAGES; n++) {
      const got = await desk.client.deliveries(props.mailbox, { folder: FOLDERS[props.view], q: q() }, { token: next, size: STARRED_PAGE }, signal);
      items.push(...got.items.filter((d) => d.isStarred));
      next = got.next;
      if (!next || items.length >= page.size) break;
    }
    return { items, next };
  };
  const list = createList(
    () => JSON.stringify([props.mailbox, props.view, q(), filter()]),
    (page, signal) =>
      filter() === 'starred' ? starred(page, signal) : desk.client.deliveries(props.mailbox, { folder: FOLDERS[props.view], q: q(), unread: filter() === 'unread' }, page, signal),
  );
  useLive([Kind.DELIVERY_CREATED, Kind.DELIVERY_UPDATED], list.reload);
  useChanges(list.reload);
  const sent = () => props.view === 'sent';
  const who = (d: DeliverySummary) => (d.direction === MailDirection.OUTBOUND ? d.to : d.from ? [d.from] : []);
  return (
    <Pane
      title={COPY.nav[props.view]}
      search={() => (
        <span class="up-search">
          <Icon name="search" />
          <Search label={COPY.search} placeholder={COPY.search} value={q()} onSearch={setQ} />
        </span>
      )}
      filters={() => <Segments label={COPY.nav[props.view]} value={filter()} options={FILTERS} onChange={setFilter} />}
    >
      <Show when={sent()}>
        <Submissions mailbox={props.mailbox} />
      </Show>
      <MailList list={list} label={COPY.nav[props.view]} empty={q() ? COPY.emptySearch : COPY.emptyFolder}>
        {(d) => (
          <MailRow
            to={place(props.view, { mailbox: props.mailbox, item: d.id })}
            open={desk.isOpen(props.view, d.id)}
            who={who(d).map(showName).join(', ') || NONE}
            address={who(d).map((a) => a.address).join(', ')}
            subject={inLine(d.subject).trim() || NONE}
            at={sent() ? (d.sentAt ?? d.receivedAt) : d.receivedAt}
            unread={d.isRead === false}
            starred={d.isStarred ?? false}
            files={d.attachmentCount}
            imported={imported(d)}
          />
        )}
      </MailList>
    </Pane>
  );
}

/** What became of a message that this mailbox sent. */
function Outcome(props: { mailbox: string; submission: string }) {
  const desk = useDesk();
  const { answer, reload } = createQuery(
    () => props.submission,
    (id, signal) => desk.client.submission(props.mailbox, id, signal),
  );
  useLive([Kind.SUBMISSION_UPDATED], reload, () => props.submission);
  return (
    <Show when={answer().data}>
      <Badges of={answer().data!} />
      <Facts
        of={[
          ...(answer().data!.agentAuthorization ? [[COPY.authorizedBy, showActor(answer().data!.agentAuthorization!.authorizedBy)] as const] : []),
          ...answer().data!.recipients.map((r) => [r.address, () => <State color={RECIPIENT_COLORS[r.state] ?? 'info'}>{named(RECIPIENT, r.state)}</State>] as const),
        ]}
      />
    </Show>
  );
}

export function Reader(props: { mailbox: string; view: FolderView; delivery: string; canDraft: boolean }) {
  const desk = useDesk();
  const { answer, reload } = createQuery(
    () => props.delivery,
    (id, signal) => desk.client.delivery(props.mailbox, id, signal),
  );
  useLive([Kind.DELIVERY_UPDATED], reload, () => props.delivery);
  const action = createAction();
  type Change = { isRead?: boolean; isStarred?: boolean; folder?: DeliveryFolder };
  const change = async (d: Delivery, to: Change) => {
    const update = (revision: bigint) => desk.client.updateDelivery(props.mailbox, d.id, { ...to, expectedRevision: revision });
    const done = await action.run(async () => {
      try {
        await update(d.revision);
      } catch (err) {
        if (!(err instanceof APIError) || err.status !== 409) throw err;
        // Something else about it changed. What the user wants still holds.
        await update((await desk.client.delivery(props.mailbox, d.id)).revision);
      }
    });
    if (!done) return;
    if (to.folder) desk.close();
    else reload();
    desk.changed();
  };
  const [answering, setAnswering] = createSignal(false, { ownedWrite: true });
  const inbound = (d: Delivery) => d.direction === MailDirection.INBOUND;
  const move = (d: Delivery, folder: DeliveryFolder, label: string, icon: IconName) => ({
    value: String(folder),
    label,
    icon,
    disabled: action.busy(),
    run: () => void change(d, { folder }),
  });
  // The first is a button of its own, the rest are in the menu.
  const moves = (d: Delivery) => [
    ...(inbound(d) && d.folder !== DeliveryFolder.INBOX ? [move(d, DeliveryFolder.INBOX, COPY.toInbox, 'inbox')] : []),
    ...(d.folder !== DeliveryFolder.ARCHIVE ? [move(d, DeliveryFolder.ARCHIVE, COPY.archive, 'archive')] : []),
  ];
  const more = (d: Delivery): MenuItem[] => [
    {
      value: 'read',
      label: d.isRead ? COPY.markUnread : COPY.markRead,
      disabled: action.busy(),
      run: () => void change(d, { isRead: !d.isRead }),
    },
    {
      value: 'star',
      label: d.isStarred ? COPY.unstar : COPY.star,
      disabled: action.busy(),
      run: () => void change(d, { isStarred: !d.isStarred }),
    },
    ...moves(d).slice(1),
    ...(d.folder !== DeliveryFolder.TRASH ? [{ ...move(d, DeliveryFolder.TRASH, COPY.toTrash, 'trash'), destructive: true }] : []),
  ];
  const bar = () => (
    <Show when={answer().data}>
      {(d) => (
        <void-actions>
          <Show when={props.canDraft && !answering()}>
            <Button variant="filled" onPress={() => setAnswering(true)}>
              <Icon name="reply" />
              {COPY.reply}
            </Button>
          </Show>
          <Show when={moves(d())[0]}>
            {(first) => (
              <Button disabled={first().disabled} onPress={() => first().run()}>
                <Show when={first().icon} keyed>
                  {(name: IconName) => <Icon name={name} />}
                </Show>
                {first().label}
              </Button>
            )}
          </Show>
          <Menu label={COPY.moreActions} items={more(d())} />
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
        <Failure error={action.error()} />
        <Show when={answer().data}>
          {(d) => (
            <>
              <h2>{inLine(d().subject).trim() || NONE}</h2>
              <div class="up-people">
                <Avatar name={showName(d().from)} of={d().from?.address ?? ''} />
                <div class="up-line">
                  <span class="up-who">{showName(d().from)}</span>
                  <Show when={d().from?.address !== showName(d().from)}>
                    <span class="up-address">{d().from?.address}</span>
                  </Show>
                  <Show when={imported(d())}>
                    <Badge>{COPY.importedBadge}</Badge>
                  </Show>
                </div>
                <Time at={inbound(d()) ? d().receivedAt : d().sentAt} full />
                <span class="up-address up-to">{`${COPY.to} ${showAddresses(d().to) || NONE}`}</span>
                <Show when={!imported(d()) && d().authSignals}>
                  {(signals) => (
                    <void-collapsible class="up-checks">
                      <void-collapsible-trigger>
                        <Icon name="checks" size={14} />
                        {COPY.senderChecks}
                      </void-collapsible-trigger>
                      <void-collapsible-content>
                        <Facts of={(['spf', 'dkim', 'dmarc'] as const).map((check) => [check.toUpperCase(), named(CHECK, signals()[check])])} />
                      </void-collapsible-content>
                    </void-collapsible>
                  )}
                </Show>
              </div>
              <Facts
                of={[
                  [COPY.replyTo, showAddresses(d().replyTo)],
                  [COPY.cc, showAddresses(d().cc)],
                  [COPY.bcc, showAddresses(d().bcc)],
                  ...(imported(d())
                    ? ([
                        [COPY.importedFrom, inLine(d().inboxImport?.accountLabel ?? '')],
                        [COPY.importFolder, d().inboxImport?.protocol === InboxImportProtocol.IMAP ? inLine(d().inboxImport!.folder) : ''],
                      ] as const)
                    : []),
                ]}
              />
              <Show when={d().submissionId}>
                <Outcome mailbox={props.mailbox} submission={d().submissionId} />
              </Show>
              <Body text={d().bodyText} blocks={d().bodyBlocks} />
              <Files files={d().attachments} link={(id) => desk.client.deliveryLink(props.mailbox, d().id, id)} />
              <Show when={d().hasHtmlSource}>
                <span data-void-type="caption">{COPY.plainText}</span>
              </Show>
            </>
          )}
        </Show>
        <Show when={answering()}>
          <Answering mailbox={props.mailbox} reply={props.delivery} onClose={() => setAnswering(false)} />
        </Show>
      </div>
    </Sheet>
  );
}
