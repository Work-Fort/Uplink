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
  SubmissionState,
  type Delivery,
  type DeliverySummary,
  type UplinkSubmission as Submission,
} from '@workfort/proto';
import { Body } from './body';
import { APIError } from './client';
import { CHECK, COPY, FAILURE, named, NONE, RECIPIENT, SUBMISSION } from './copy';
import { Files } from './files';
import { inLine, showActor, showAddress, showAddresses, when } from './format';
import { Link, useDesk } from './nav';
import { createQuery } from './query';
import { NEW, place, type View } from './route';
import { Badge, Button, Choice, createAction, createList, Facts, Failure, ListTable, Loading, Search, Trouble, useLive, type Color } from './ui';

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

function StateBadge(props: { state: SubmissionState }) {
  return <Badge color={COLORS[props.state] ?? 'info'}>{named(SUBMISSION, props.state)}</Badge>;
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
    <void-actions>
      <StateBadge state={props.of.state} />
      <Provenance of={props.of} />
      <Show when={why()}>
        <Badge color="error">{why()!}</Badge>
      </Show>
    </void-actions>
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
  const some = () => state() !== SubmissionState.UNSPECIFIED || (list.answer().data?.items.length ?? 0) > 0;
  const recipients = (s: Submission) => {
    const more = s.recipients.length - MOST;
    return s.recipients.slice(0, MOST).map((r) => r.address).join(', ') + (more > 0 ? ` +${more}` : '');
  };
  return (
    <Show when={some()}>
      <Choice
        label={COPY.status}
        value={String(state())}
        options={[{ value: '0', label: NONE }, ...STATES]}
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
    </Show>
  );
}

export function Folder(props: { mailbox: string; view: FolderView }) {
  const desk = useDesk();
  const [q, setQ] = createSignal('');
  const list = createList(
    () => JSON.stringify([props.mailbox, props.view, q()]),
    (page, signal) => desk.client.deliveries(props.mailbox, { folder: FOLDERS[props.view], q: q() }, page, signal),
  );
  useLive([Kind.DELIVERY_CREATED, Kind.DELIVERY_UPDATED], list.reload);
  const sent = () => props.view === 'sent';
  const who = (d: DeliverySummary) => (d.direction === MailDirection.OUTBOUND ? showAddresses(d.to) || NONE : showAddress(d.from));
  const subject = (d: DeliverySummary) => inLine(d.subject).trim() || NONE;
  return (
    <void-stack>
      <Show when={sent()}>
        <Submissions mailbox={props.mailbox} />
      </Show>
      <Search label={COPY.search} placeholder={COPY.search} value={q()} onSearch={setQ} />
      <ListTable
        list={list}
        label={COPY.nav[props.view]}
        empty={q() ? COPY.emptySearch : COPY.emptyFolder}
        columns={[COPY.subject, sent() ? COPY.to : COPY.from, COPY.date]}
      >
        {(d) => (
          <tr>
            <td>
              <Link to={place(props.view, { mailbox: props.mailbox, item: d.id })}>
                <Show when={d.isRead === false} fallback={subject(d)}>
                  <strong>{subject(d)}</strong>
                </Show>
              </Link>
              <Show when={imported(d)}>
                {' '}
                <Badge color="info">{COPY.importedBadge}</Badge>
              </Show>
              <Show when={d.isStarred}>
                {' '}
                <span role="img" aria-label={COPY.star}>
                  ★
                </span>
              </Show>
              <Show when={d.attachmentCount > 0}>
                {' '}
                <Badge>{`${COPY.attachments} ${d.attachmentCount}`}</Badge>
              </Show>
            </td>
            <td>{who(d)}</td>
            <td>{when(sent() ? (d.sentAt ?? d.receivedAt) : d.receivedAt)}</td>
          </tr>
        )}
      </ListTable>
    </void-stack>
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
          ...answer().data!.recipients.map((r) => [r.address, named(RECIPIENT, r.state)] as const),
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
    if (to.folder) desk.go(place(props.view, { mailbox: props.mailbox }));
    else reload();
  };
  return (
    <void-stack>
      <Trouble answer={answer()} reload={reload} />
      <Show when={!answer().data && answer().loading}>
        <Loading />
      </Show>
      <Show when={answer().data}>
        {(shown) => {
          const d = () => shown();
          const inbound = () => d().direction === MailDirection.INBOUND;
          return (
            <>
              <h2>{inLine(d().subject).trim() || NONE}</h2>
              <Show when={imported(d())}>
                <void-actions>
                  <Badge color="info">{COPY.importedBadge}</Badge>
                </void-actions>
              </Show>
              <void-actions>
                <Show when={props.canDraft}>
                  <Button variant="filled" onPress={() => desk.go(place('drafts', { mailbox: props.mailbox, item: NEW, reply: d().id }))}>
                    {COPY.reply}
                  </Button>
                </Show>
                <Button disabled={action.busy()} onPress={() => void change(d(), { isRead: !d().isRead })}>
                  {d().isRead ? COPY.markUnread : COPY.markRead}
                </Button>
                <Button disabled={action.busy()} onPress={() => void change(d(), { isStarred: !d().isStarred })}>
                  {d().isStarred ? COPY.unstar : COPY.star}
                </Button>
                <Show when={d().folder !== DeliveryFolder.ARCHIVE}>
                  <Button disabled={action.busy()} onPress={() => void change(d(), { folder: DeliveryFolder.ARCHIVE })}>
                    {COPY.archive}
                  </Button>
                </Show>
                <Show when={d().folder !== DeliveryFolder.TRASH}>
                  <Button disabled={action.busy()} onPress={() => void change(d(), { folder: DeliveryFolder.TRASH })}>
                    {COPY.toTrash}
                  </Button>
                </Show>
                <Show when={inbound() && d().folder !== DeliveryFolder.INBOX}>
                  <Button disabled={action.busy()} onPress={() => void change(d(), { folder: DeliveryFolder.INBOX })}>
                    {COPY.toInbox}
                  </Button>
                </Show>
              </void-actions>
              <Failure error={action.error()} />
              <Facts
                of={[
                  [COPY.from, showAddress(d().from)],
                  [COPY.replyTo, showAddresses(d().replyTo)],
                  [COPY.to, showAddresses(d().to)],
                  [COPY.cc, showAddresses(d().cc)],
                  [COPY.bcc, showAddresses(d().bcc)],
                  inbound() ? [COPY.received, when(d().receivedAt)] : [COPY.nav.sent, when(d().sentAt)],
                  ...(imported(d())
                    ? ([
                        [COPY.importedFrom, inLine(d().inboxImport?.accountLabel ?? '')],
                        [COPY.importFolder, d().inboxImport?.protocol === InboxImportProtocol.IMAP ? inLine(d().inboxImport!.folder) : ''],
                      ] as const)
                    : []),
                ]}
              />
              <Show when={!imported(d()) && d().authSignals}>
                {(signals) => (
                  <void-collapsible>
                    <void-collapsible-trigger>{COPY.senderChecks}</void-collapsible-trigger>
                    <void-collapsible-content>
                      <Facts
                        of={(['spf', 'dkim', 'dmarc'] as const).map((check) => [
                          check.toUpperCase(),
                          named(CHECK, signals()[check]),
                        ])}
                      />
                    </void-collapsible-content>
                  </void-collapsible>
                )}
              </Show>
              <Show when={d().submissionId}>
                <Outcome mailbox={props.mailbox} submission={d().submissionId} />
              </Show>
              <Show when={d().hasHtmlSource}>
                <span data-void-type="caption">{COPY.plainText}</span>
              </Show>
              <Body text={d().bodyText} blocks={d().bodyBlocks} />
              <Files files={d().attachments} link={(id) => desk.client.deliveryLink(props.mailbox, d().id, id)} />
            </>
          );
        }}
      </Show>
    </void-stack>
  );
}
