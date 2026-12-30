// SPDX-License-Identifier: Apache-2.0
// Drafts: writing, the review queue, and sending. What is sent is exactly the
// revision and snapshot that the person was shown.
import { createEffect, createSignal, onCleanup, Show, untrack } from 'solid-js';
import { DraftStatus, MailboxEventKind as Kind, MailDirection, type Delivery, type Draft, type SenderIdentity } from '@workfort/proto';
import { PlainText } from './body';
import { APIError, createKeys } from './client';
import { COPY, DRAFT, named, NONE } from './copy';
import { on } from './events';
import { Files } from './files';
import { inLine, readAddresses, showAddress, showAddresses, when } from './format';
import { Link, useDesk } from './nav';
import { createQuery } from './query';
import { NEW, place } from './route';
import { ActionDialog, Badge, Button, Choice, createAction, createList, Facts, Failure, ListTable, Loading, Menu, Notice, Text, Trouble, useLive } from './ui';

const DRAFT_EVENTS = [Kind.DRAFT_CREATED, Kind.DRAFT_UPDATED, Kind.DRAFT_DELETED];

/** Only a draft that a user created goes out without approval. */
export const byUser = (d: Draft | undefined): boolean => d?.author?.kind === 'user';
const byAgent = (d: Draft): boolean => d.author?.kind === 'agent';
const conflict = (err: unknown): boolean => err instanceof APIError && err.status === 409;

export function DraftList(props: { mailbox: string; view: 'drafts' | 'review' }) {
  const desk = useDesk();
  const status = () => (props.view === 'review' ? DraftStatus.PENDING_REVIEW : DraftStatus.EDITING);
  const list = createList(
    () => JSON.stringify([props.mailbox, props.view]),
    (page, signal) => desk.client.drafts(props.mailbox, status(), page, signal),
  );
  useLive(DRAFT_EVENTS, list.reload);
  return (
    <ListTable
      list={list}
      label={COPY.nav[props.view]}
      empty={props.view === 'review' ? COPY.emptyReview : COPY.emptyDrafts}
      columns={[COPY.subject, COPY.from, COPY.to, COPY.updated]}
    >
      {(d) => (
        <tr>
          <td>
            <void-cluster>
              <Link to={place(props.view, { mailbox: props.mailbox, item: d.id })}>{inLine(d.subject).trim() || NONE}</Link>
              <Show when={byAgent(d)}>
                <Badge color="info">{COPY.byAgent}</Badge>
              </Show>
            </void-cluster>
          </td>
          <td>{showAddress(d.from)}</td>
          <td>{showAddresses(d.to) || NONE}</td>
          <td>{when(d.updatedAt)}</td>
        </tr>
      )}
    </ListTable>
  );
}

/** Follows the revisions of a draft that others make while it is shown. */
function createStale(id: () => string | undefined, shown: () => bigint, busy: () => boolean) {
  const [seen, setSeen] = createSignal<bigint | 'gone'>(0n, { ownedWrite: true });
  const [refused, setRefused] = createSignal(false, { ownedWrite: true });
  let newest = 0n;
  onCleanup(
    useDesk().live.on(DRAFT_EVENTS, (event) => {
      if (!event || event.resourceId !== id()) return;
      if (event.kind === Kind.DRAFT_DELETED) setSeen('gone');
      else if (event.revision > newest) setSeen((newest = event.revision));
    }),
  );
  return {
    // Our own changes are told too, maybe before their answer is here.
    is: () => refused() || (!busy() && (seen() === 'gone' || (seen() as bigint) > shown())),
    refuse: () => setRefused(true),
    clear() {
      newest = 0n;
      setSeen(0n);
      setRefused(false);
    },
  };
}

function StaleNotice(props: { reload: () => void }) {
  return (
    <Notice
      color="warning"
      action={
        <Button size="sm" onPress={props.reload}>
          {COPY.reload}
        </Button>
      }
    >
      {COPY.stale}
    </Notice>
  );
}

/** All that is sent, as the service has it. */
function Snapshot(props: { draft: Draft }) {
  const desk = useDesk();
  return (
    <>
      <Facts
        of={[
          [COPY.from, showAddress(props.draft.from)],
          [COPY.to, showAddresses(props.draft.to)],
          [COPY.cc, showAddresses(props.draft.cc)],
          [COPY.bcc, showAddresses(props.draft.bcc)],
          [COPY.replyTo, showAddresses(props.draft.replyTo)],
          [COPY.subject, inLine(props.draft.subject)],
        ]}
      />
      <PlainText text={props.draft.bodyText} />
      <Files files={props.draft.attachments} link={(id) => desk.client.draftLink(props.draft, id)} />
    </>
  );
}

function ConfirmSend(props: { draft: Draft; keyFor: (request: string) => string; stale: boolean; onStale: () => void; reload: () => void; onClose: () => void }) {
  const desk = useDesk();
  const [sure, setSure] = createSignal(false);
  // The dialog stays with the draft that it opened with, whatever comes in later.
  const draft = props.draft;
  const send = async () => {
    try {
      await desk.client.submit(draft, props.keyFor(JSON.stringify([draft.id, String(draft.revision), draft.snapshotHash])));
    } catch (err) {
      if (!conflict(err)) throw err;
      return props.onStale();
    }
    desk.go(place('sent', { mailbox: draft.mailboxId }));
  };
  return (
    <ActionDialog title={COPY.confirmTitle} action={COPY.confirmSend} disabled={!sure() || props.stale} run={send} onClose={props.onClose}>
      <Show when={props.stale}>
        <StaleNotice reload={props.reload} />
      </Show>
      <p>{COPY.confirmBody}</p>
      <Snapshot draft={draft} />
      <void-checkbox prop:checked={sure()} ref={on<{ checked: boolean }>('void-change', (d) => setSure(d.checked))}>
        {COPY.confirmCheck}
      </void-checkbox>
    </ActionDialog>
  );
}

function DeleteDraft(props: { draft: Draft; onStale: () => void; onClose: () => void; done: () => void }) {
  const desk = useDesk();
  const run = async () => {
    try {
      await desk.client.deleteDraft(props.draft);
    } catch (err) {
      if (!conflict(err)) throw err;
      return props.onStale();
    }
    props.done();
  };
  return (
    <ActionDialog title={COPY.deleteDraft} action={COPY.deleteDraft} color="error" run={run} onClose={props.onClose}>
      <Facts of={[[COPY.subject, inLine(props.draft.subject)]]} />
    </ActionDialog>
  );
}

/** A draft that waits for review, read-only. */
export function Review(props: { mailbox: string; id: string; canDraft: boolean }) {
  const desk = useDesk();
  const { answer, reload } = createQuery(
    () => props.id,
    (id, signal) => desk.client.draft(props.mailbox, id, signal),
  );
  const [dialog, setDialog] = createSignal<'send' | 'delete' | ''>('', { ownedWrite: true });
  const keyFor = createKeys();
  const draft = () => answer().data;
  const stale = createStale(() => props.id, () => draft()?.revision ?? 0n, () => !draft());
  const again = () => {
    setDialog('');
    stale.clear();
    reload();
  };
  const close = () => setDialog('');
  const waiting = () => draft()?.status === DraftStatus.PENDING_REVIEW;
  return (
    <void-stack>
      <div>
        <Link to={place('review', { mailbox: props.mailbox })}>{COPY.back}</Link>
      </div>
      <Show when={stale.is()}>
        <StaleNotice reload={again} />
      </Show>
      <Trouble answer={answer()} reload={again} />
      <Show when={!draft() && answer().loading}>
        <Loading />
      </Show>
      <Show when={draft()}>
        <h2>{inLine(draft()!.subject).trim() || NONE}</h2>
        <void-cluster>
          <Badge>{named(DRAFT, draft()!.status)}</Badge>
          <Show when={byAgent(draft()!)}>
            <Badge color="info">{COPY.byAgent}</Badge>
          </Show>
        </void-cluster>
        <void-card variant="bordered">
          <void-card-body>
            <void-stack>
              <Snapshot draft={draft()!} />
            </void-stack>
          </void-card-body>
        </void-card>
        <Show when={waiting()}>
          <void-actions>
            <Button variant="filled" disabled={stale.is()} onPress={() => setDialog('send')}>
              {byUser(draft()) ? COPY.send : COPY.approve}
            </Button>
            <Show when={props.canDraft}>
              <Button color="error" disabled={stale.is()} onPress={() => setDialog('delete')}>
                {COPY.deleteDraft}
              </Button>
            </Show>
          </void-actions>
        </Show>
        <Show when={dialog() === 'send'}>
          <ConfirmSend draft={draft()!} keyFor={keyFor} stale={stale.is()} onStale={stale.refuse} reload={again} onClose={close} />
        </Show>
        <Show when={dialog() === 'delete'}>
          <DeleteDraft draft={draft()!} onStale={stale.refuse} onClose={close} done={() => desk.go(place('review', { mailbox: props.mailbox }))} />
        </Show>
      </Show>
    </void-stack>
  );
}

interface Form {
  from: string;
  to: string;
  cc: string;
  bcc: string;
  replyTo: string;
  subject: string;
  message: string;
  inReplyTo: string;
}

const BLANK: Form = { from: '', to: '', cc: '', bcc: '', replyTo: '', subject: '', message: '', inReplyTo: '' };

function answerTo(d: Delivery, from: string): Form {
  const to = d.direction === MailDirection.OUTBOUND ? d.to : d.replyTo.length > 0 ? d.replyTo : d.from ? [d.from] : [];
  const quoted = d.bodyText.trimEnd().split('\n').map((line) => (line.startsWith('>') ? `>${line}` : `> ${line}`));
  return {
    ...BLANK,
    from,
    to: showAddresses(to),
    subject: /^re:/i.test(d.subject) ? d.subject : `Re: ${d.subject}`,
    message: `\n\n${quoted.join('\n')}\n`,
    inReplyTo: d.id,
  };
}

/** Writes a new draft, an answer, or a draft that is there already. */
export function Composer(props: { mailbox: string; id: string; reply: string; senders: readonly SenderIdentity[] }) {
  const desk = useDesk();
  const [draft, setDraft] = createSignal<Draft | undefined>(undefined, { ownedWrite: true });
  const [form, setForm] = createSignal<Form>(BLANK, { ownedWrite: true });
  const [ready, setReady] = createSignal(false, { ownedWrite: true });
  const [dialog, setDialog] = createSignal<'send' | 'delete' | ''>('', { ownedWrite: true });
  const [paused, setPaused] = createSignal(false, { ownedWrite: true });
  const loading = createAction();
  const action = createAction();
  const keyFor = createKeys();
  // What the signals will say, for code that runs before they do.
  let current: Draft | undefined;
  let written = BLANK;
  let saved = '';
  let picker: HTMLInputElement | undefined;
  let gone = false;
  onCleanup(() => {
    gone = true;
  });

  const stale = createStale(() => draft()?.id, () => draft()?.revision ?? 0n, action.busy);
  const own = (d: Draft): string => {
    // The service answers with the sender's Reply-To when the draft has none.
    const sender = props.senders.find((s) => s.id === d.senderIdentityId);
    const inherited = d.replyTo.length === 1 && d.replyTo[0]!.address === sender?.replyToAddress && !d.replyTo[0]!.displayName;
    return inherited ? '' : showAddresses(d.replyTo);
  };
  const write = (next: Form) => setForm((written = next));
  const set = (field: keyof Form) => (value: string) => write({ ...written, [field]: value });
  const keep = (d: Draft) => setDraft((current = d));

  const load = () =>
    loading.run(async () => {
      const id = current?.id ?? (props.id === NEW ? '' : props.id);
      const first = untrack(() => props.senders[0]?.id ?? '');
      if (id) {
        const d = await desk.client.draft(props.mailbox, id);
        if (gone) return;
        if (d.status === DraftStatus.SUBMITTED) return desk.go(place('sent', { mailbox: props.mailbox }));
        keep(d);
        write({
          from: d.senderIdentityId,
          to: showAddresses(d.to),
          cc: showAddresses(d.cc),
          bcc: showAddresses(d.bcc),
          replyTo: own(d),
          subject: d.subject,
          message: d.bodyText,
          inReplyTo: d.inReplyToDeliveryId,
        });
        saved = JSON.stringify(written);
      } else if (props.reply) {
        const d = await desk.client.delivery(props.mailbox, props.reply);
        if (gone) return;
        write(answerTo(d, first));
      } else {
        write({ ...BLANK, from: first });
      }
      setReady(true);
    });
  const reload = () => {
    setDialog('');
    stale.clear();
    action.clear();
    void load();
  };
  createEffect(
    () => props.mailbox,
    (mailbox) => {
      void load();
      desk.client.mailboxQuota(mailbox).then(
        (q) => !gone && setPaused(q.throttleState > 1),
        () => {}, // sending says it too
      );
    },
  );

  /** The draft as it is written now, on the server. */
  async function save(): Promise<Draft> {
    const now = JSON.stringify(written);
    if (current && now === saved) return current;
    const f = written;
    const content = {
      senderIdentityId: f.from,
      replyTo: readAddresses(f.replyTo),
      to: readAddresses(f.to),
      cc: readAddresses(f.cc),
      bcc: readAddresses(f.bcc),
      subject: f.subject,
      bodyText: f.message,
      inReplyToDeliveryId: f.inReplyTo,
    };
    const isNew = !current;
    const d = current ? await desk.client.updateDraft(current, content) : await desk.client.createDraft(props.mailbox, content);
    keep(d);
    saved = now;
    // The address of the draft, without leaving what is being written.
    if (isNew && !gone) window.history.replaceState(null, '', desk.href(place('drafts', { mailbox: props.mailbox, item: d.id })));
    return d;
  }
  /** Runs a change of the draft. Someone else's change in between isn't overwritten. */
  const act = (what: () => Promise<unknown>) =>
    action.run(async () => {
      try {
        await what();
      } catch (err) {
        if (!conflict(err)) throw err;
        stale.refuse();
      }
    });
  const attach = async (files: File[]) => {
    await act(async () => {
      let d = await save();
      for (const file of files) keep((d = await desk.client.attach(d, file)));
    });
  };
  const review = () =>
    act(async () => {
      keep(await desk.client.requestReview(await save()));
      if (!gone) desk.go(place('review', { mailbox: props.mailbox }));
    });
  const send = () =>
    act(async () => {
      await save();
      if (!gone) setDialog('send');
    });
  const close = () => setDialog('');
  /** What an agent wrote is sent only after a review. */
  const sendable = () => !draft() || byUser(draft());
  const blocked = () => action.busy() || stale.is();
  const options = () => {
    const known = props.senders.map((s) => ({ value: s.id, label: showAddress(s) }));
    const d = draft();
    // The sender of an older draft may not be usable any more.
    return d && !known.some((o) => o.value === d.senderIdentityId) ? [{ value: d.senderIdentityId, label: showAddress(d.from) }, ...known] : known;
  };
  return (
    <void-stack>
      <Show when={paused()}>
        <Notice color="warning">{COPY.quota}</Notice>
      </Show>
      <Show when={loading.error()}>
        <Failure error={loading.error()} />
        <void-actions>
          <Button onPress={reload}>{COPY.reload}</Button>
        </void-actions>
      </Show>
      <Show when={!ready() && loading.busy()}>
        <Loading />
      </Show>
      <Show when={ready()}>
        <Show when={stale.is()}>
          <StaleNotice reload={reload} />
        </Show>
        <Show when={draft() && byAgent(draft()!)}>
          <div>
            <Badge color="info">{COPY.byAgent}</Badge>
          </div>
        </Show>
        <Choice label={COPY.from} value={form().from} options={options()} onChange={set('from')} />
        <Text label={COPY.to} value={form().to} onInput={set('to')} />
        <Text label={COPY.cc} value={form().cc} onInput={set('cc')} />
        <Text label={COPY.bcc} value={form().bcc} onInput={set('bcc')} />
        <Text label={COPY.replyTo} value={form().replyTo} onInput={set('replyTo')} />
        <Text label={COPY.subject} value={form().subject} onInput={set('subject')} />
        <void-field label={COPY.message}>
          <void-textarea autosize rows={10} prop:value={form().message} ref={on<{ value: string }>('void-input', (d) => set('message')(d.value))} />
        </void-field>
        <Files
          files={draft()?.attachments ?? []}
          link={(id) => desk.client.draftLink(current!, id)}
          busy={blocked()}
          remove={(id) => void act(async () => keep(await desk.client.detach(await save(), id)))}
        />
        <Failure error={action.error()} />
        <void-actions>
          <Show
            when={sendable()}
            fallback={
              <Button variant="filled" disabled={blocked()} onPress={() => void review()}>
                {COPY.requestReview}
              </Button>
            }
          >
            <Button variant="filled" disabled={blocked()} onPress={() => void send()}>
              {COPY.send}
            </Button>
          </Show>
          <Button disabled={blocked()} onPress={() => void act(save)}>
            {COPY.saveDraft}
          </Button>
          <Button disabled={blocked()} onPress={() => picker?.click()}>
            {COPY.addFile}
          </Button>
          <Menu
            label={COPY.moreActions}
            items={[
              ...(sendable() ? [{ value: 'review', label: COPY.requestReview, disabled: blocked(), run: () => void review() }] : []),
              ...(draft() ? [{ value: 'delete', label: COPY.deleteDraft, disabled: blocked(), destructive: true, run: () => setDialog('delete') }] : []),
            ]}
          />
        </void-actions>
        <input
          type="file"
          multiple
          hidden
          aria-label={COPY.addFile}
          ref={(el: HTMLInputElement) => {
            picker = el;
          }}
          onChange={(e: Event) => {
            const input = e.currentTarget as HTMLInputElement;
            const files = [...(input.files ?? [])];
            input.value = ''; // so that the same file can be chosen again
            if (files.length > 0) void attach(files);
          }}
        />
        <Show when={dialog() === 'send' && draft()}>
          <ConfirmSend draft={draft()!} keyFor={keyFor} stale={stale.is()} onStale={stale.refuse} reload={reload} onClose={close} />
        </Show>
        <Show when={dialog() === 'delete' && draft()}>
          <DeleteDraft draft={draft()!} onStale={stale.refuse} onClose={close} done={() => desk.go(place('drafts', { mailbox: props.mailbox }))} />
        </Show>
      </Show>
    </void-stack>
  );
}
