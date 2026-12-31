// SPDX-License-Identifier: Apache-2.0
// Drafts: writing, the review queue, and sending. What is sent is exactly the
// revision and snapshot that the person was shown.
import { createEffect, createSignal, onCleanup, Show, untrack } from 'solid-js';
import { DraftStatus, MailboxEventKind as Kind, MailDirection, type Delivery, type Draft, type SenderIdentity } from '@workfort/proto';
import { APIError, createKeys } from './client';
import { COPY, DRAFT, named, NONE } from './copy';
import { DraftBody, Editor, type Written } from './editor';
import { Files } from './files';
import { inLine, readAddresses, showAddress, showAddresses, showName } from './format';
import { Icon } from './icons';
import { Pane, Sheet } from './layout';
import { useDesk } from './nav';
import { createQuery, type Answer } from './query';
import { NEW, place } from './route';
import { MailList, MailRow } from './rows';
import { ActionDialog, Badge, Button, Choice, createAction, createList, Facts, Failure, Loading, Menu, Notice, Text, Trouble, useChanges, useLive } from './ui';

/** More than fits in a row. */
const PREVIEW = 200;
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
  useChanges(list.reload);
  return (
    <Pane title={COPY.nav[props.view]}>
      <MailList list={list} label={COPY.nav[props.view]} empty={props.view === 'review' ? COPY.emptyReview : COPY.emptyDrafts}>
        {(d) => (
          <MailRow
            to={place(props.view, { mailbox: props.mailbox, item: d.id })}
            open={desk.isOpen(props.view, d.id)}
            who={d.to.map(showName).join(', ') || NONE}
            address={showAddresses(d.to)}
            subject={inLine(d.subject).trim() || NONE}
            preview={inLine(d.bodyText.slice(0, PREVIEW)).replace(/\s+/g, ' ').trim()}
            at={d.updatedAt}
            files={d.attachments.length}
            byAgent={byAgent(d)}
          />
        )}
      </MailList>
    </Pane>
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
      <DraftBody text={props.draft.bodyText} html={props.draft.bodyHtml ?? ''} />
      <Files files={props.draft.attachments} link={(id) => desk.client.draftLink(props.draft, id)} />
    </>
  );
}

/** Sends a draft as it was shown. The same one goes out only once, however often that is tried. */
function createSend() {
  const desk = useDesk();
  const keyFor = createKeys();
  return (d: Draft) => desk.client.submit(d, keyFor(JSON.stringify([d.id, String(d.revision), d.snapshotHash])));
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
  const [deleting, setDeleting] = createSignal(false, { ownedWrite: true });
  const action = createAction();
  const submit = createSend();
  let gone = false;
  onCleanup(() => {
    gone = true;
  });
  const draft = () => answer().data;
  const stale = createStale(() => props.id, () => draft()?.revision ?? 0n, () => !draft() || action.busy());
  const again = () => {
    setDeleting(false);
    stale.clear();
    action.clear();
    reload();
  };
  const send = (d: Draft) =>
    action.run(async () => {
      try {
        await submit(d);
      } catch (err) {
        if (!conflict(err)) throw err;
        return stale.refuse();
      }
      if (!gone) desk.go(place('sent', { mailbox: d.mailboxId }));
      desk.changed();
    });
  const blocked = () => stale.is() || action.busy();
  const waiting = () => draft()?.status === DraftStatus.PENDING_REVIEW;
  const bar = () => (
    <Show when={waiting()}>
      <void-actions>
        <Button variant="filled" disabled={blocked()} onPress={() => void send(draft()!)}>
          {byUser(draft()) ? COPY.send : COPY.approve}
        </Button>
        <Show when={props.canDraft}>
          <Button color="error" disabled={blocked()} onPress={() => setDeleting(true)}>
            {COPY.deleteDraft}
          </Button>
        </Show>
      </void-actions>
    </Show>
  );
  return (
    <Sheet kind="reading" label={COPY.nav.review} bar={bar()} onClose={desk.close}>
      <div class="up-message">
        <Show when={stale.is()}>
          <StaleNotice reload={again} />
        </Show>
        <Trouble answer={answer()} reload={again} />
        <Failure error={action.error()} />
        <Show when={!draft() && answer().loading}>
          <Loading />
        </Show>
        <Show when={draft()}>
          <h2>{inLine(draft()!.subject).trim() || NONE}</h2>
          <void-cluster>
            <Badge>{named(DRAFT, draft()!.status)}</Badge>
            <Show when={byAgent(draft()!)}>
              <Badge color="notice">{COPY.byAgent}</Badge>
            </Show>
          </void-cluster>
          <Snapshot draft={draft()!} />
          <Show when={deleting()}>
            <DeleteDraft
              draft={draft()!}
              onStale={stale.refuse}
              onClose={() => setDeleting(false)}
              done={() => {
                desk.close();
                desk.changed();
              }}
            />
          </Show>
        </Show>
      </div>
    </Sheet>
  );
}

interface Form {
  from: string;
  to: string;
  cc: string;
  bcc: string;
  replyTo: string;
  subject: string;
  message: Written;
  inReplyTo: string;
}

const BLANK: Form = { from: '', to: '', cc: '', bcc: '', replyTo: '', subject: '', message: { text: '', html: '' }, inReplyTo: '' };

function answerTo(d: Delivery, from: string): Form {
  const to = d.direction === MailDirection.OUTBOUND ? d.to : d.replyTo.length > 0 ? d.replyTo : d.from ? [d.from] : [];
  const quoted = d.bodyText.trimEnd().split('\n').map((line) => (line.startsWith('>') ? `>${line}` : `> ${line}`));
  return {
    ...BLANK,
    from,
    to: showAddresses(to),
    subject: /^re:/i.test(d.subject) ? d.subject : `Re: ${d.subject}`,
    message: { text: `\n\n${quoted.join('\n')}\n`, html: '' },
    inReplyTo: d.id,
  };
}

/** Those that a mailbox can send from now. */
export type Senders = () => { answer: Answer<SenderIdentity[]>; reload: () => void };

/** Writes in a sheet of its own, beside the list. */
export function Compose(props: { mailbox: string; id: string; reply: string; senders: Senders }) {
  const desk = useDesk();
  return (
    <Sheet kind="composer" label={COPY.compose} bar={<h2>{COPY.compose}</h2>} onClose={desk.close}>
      <Writing {...props} onDeleted={desk.close} />
    </Sheet>
  );
}

/** Answers a message right under it. */
export function Answering(props: { mailbox: string; reply: string; onClose: () => void }) {
  const desk = useDesk();
  return (
    <section class="up-reply" aria-label={COPY.reply}>
      <Writing mailbox={props.mailbox} id={NEW} reply={props.reply} senders={desk.senders} inline onDeleted={props.onClose} />
    </section>
  );
}

function Writing(props: { mailbox: string; id: string; reply: string; senders: Senders; inline?: boolean; onDeleted: () => void }) {
  const senders = () => props.senders().answer;
  return (
    <>
      <Show when={!senders().data}>
        <div class="up-note">
          <Trouble answer={senders()} reload={props.senders().reload} />
          <Show when={senders().loading}>
            <Loading />
          </Show>
        </div>
      </Show>
      <Show when={senders().data}>
        <Composer mailbox={props.mailbox} id={props.id} reply={props.reply} senders={senders().data!} inline={props.inline} onDeleted={props.onDeleted} />
      </Show>
    </>
  );
}

/** Writes a new draft, an answer, or a draft that is there already. */
function Composer(props: { mailbox: string; id: string; reply: string; senders: readonly SenderIdentity[]; inline?: boolean; onDeleted: () => void }) {
  const desk = useDesk();
  const [draft, setDraft] = createSignal<Draft | undefined>(undefined, { ownedWrite: true });
  const [form, setForm] = createSignal<Form>(BLANK, { ownedWrite: true });
  /** What the editor starts with. It has what is written since. */
  const [start, setStart] = createSignal<Written>(BLANK.message, { ownedWrite: true });
  const [ready, setReady] = createSignal(false, { ownedWrite: true });
  const [deleting, setDeleting] = createSignal(false, { ownedWrite: true });
  /** Whether the fields that most mail doesn't need are shown from the start. */
  const [rare, setRare] = createSignal(false, { ownedWrite: true });
  const [paused, setPaused] = createSignal(false, { ownedWrite: true });
  const loading = createAction();
  const action = createAction();
  const submit = createSend();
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
  const set = (field: Exclude<keyof Form, 'message'>) => (value: string) => write({ ...written, [field]: value });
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
          message: { text: d.bodyText, html: d.bodyHtml ?? '' },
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
      setStart(written.message);
      setRare([written.cc, written.bcc, written.replyTo].some(Boolean));
      setReady(true);
    });
  const reload = () => {
    setDeleting(false);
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
      bodyText: f.message.text,
      bodyHtml: f.message.html || undefined,
      inReplyToDeliveryId: f.inReplyTo,
    };
    const isNew = !current;
    const d = current ? await desk.client.updateDraft(current, content) : await desk.client.createDraft(props.mailbox, content);
    keep(d);
    saved = now;
    // The address of the draft, without leaving what is being written.
    if (isNew && !gone && !props.inline) window.history.replaceState(null, '', desk.href(place('drafts', { mailbox: props.mailbox, item: d.id })));
    return d;
  }
  /** Runs a change of the draft. Someone else's change in between isn't overwritten. */
  const act = (what: () => Promise<unknown>) =>
    action.run(async () => {
      try {
        await what();
        desk.changed();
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
      await submit(await save());
      if (!gone) desk.go(place('sent', { mailbox: props.mailbox }));
    });
  /** What an agent wrote is sent only after a review. */
  const sendable = () => !draft() || byUser(draft());
  const blocked = () => action.busy() || stale.is();
  const options = () => {
    const known = props.senders.map((s) => ({ value: s.id, label: showAddress(s) }));
    const d = draft();
    // The sender of an older draft may not be usable any more.
    return d && !known.some((o) => o.value === d.senderIdentityId) ? [{ value: d.senderIdentityId, label: showAddress(d.from) }, ...known] : known;
  };
  const pick = () => picker?.click();
  // Where the writing starts: an answer has its recipient, and its text goes above what it quotes.
  let writing: HTMLElement | undefined;
  createEffect(ready, (is) => {
    if (!is || props.id !== NEW) return;
    requestAnimationFrame(() => {
      if (gone) return;
      if (props.reply) {
        if (props.inline) writing?.scrollIntoView?.({ block: 'start' });
        const text = writing?.querySelector<HTMLElement>('[contenteditable]');
        text?.focus({ preventScroll: true });
        if (text) document.getSelection()?.collapse(text.firstChild ?? text, 0);
      } else writing?.querySelector<HTMLElement>('void-input input')?.focus({ preventScroll: true });
    });
  });
  return (
    <div
      class="up-writing"
      ref={(el: HTMLElement) => {
        writing = el;
      }}
    >
      <div class="up-fields">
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
            <div class="up-by">
              <Badge color="notice">{COPY.byAgent}</Badge>
            </div>
          </Show>
          <Choice label={COPY.from} value={form().from} options={options()} onChange={set('from')} />
          <Text label={COPY.to} value={form().to} onInput={set('to')} />
          <void-collapsible class="up-rare" prop:open={rare()}>
            <void-collapsible-trigger>{[COPY.cc, COPY.bcc, COPY.replyTo].join(' · ')}</void-collapsible-trigger>
            <void-collapsible-content>
              <Text label={COPY.cc} value={form().cc} onInput={set('cc')} />
              <Text label={COPY.bcc} value={form().bcc} onInput={set('bcc')} />
              <Text label={COPY.replyTo} value={form().replyTo} onInput={set('replyTo')} />
            </void-collapsible-content>
          </void-collapsible>
          <Text label={COPY.subject} value={form().subject} onInput={set('subject')} />
          <Editor label={COPY.message} start={start()} onInput={(message) => write({ ...written, message })} />
          <Files
            files={draft()?.attachments ?? []}
            link={(id) => desk.client.draftLink(current!, id)}
            busy={blocked()}
            remove={(id) => void act(async () => keep(await desk.client.detach(await save(), id)))}
          />
          <div class="up-attach">
            <Button size="sm" disabled={blocked()} onPress={pick}>
              <Icon name="clip" size={14} />
              {COPY.attach}
            </Button>
          </div>
        </Show>
      </div>
      <Show when={ready()}>
        <footer class="up-foot">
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
                <Icon name="sent" />
                {COPY.send}
              </Button>
            </Show>
            <Button disabled={blocked()} onPress={() => void act(save)}>
              {COPY.saveDraft}
            </Button>
            <Menu
              label={COPY.moreActions}
              items={[
                { value: 'file', label: COPY.addFile, disabled: blocked(), run: pick },
                ...(sendable() ? [{ value: 'review', label: COPY.requestReview, disabled: blocked(), run: () => void review() }] : []),
                ...(draft() ? [{ value: 'delete', label: COPY.deleteDraft, disabled: blocked(), destructive: true, run: () => setDeleting(true) }] : []),
              ]}
            />
          </void-actions>
        </footer>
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
        <Show when={deleting() && draft()}>
          <DeleteDraft
            draft={draft()!}
            onStale={stale.refuse}
            onClose={() => setDeleting(false)}
            done={() => {
              props.onDeleted();
              desk.changed();
            }}
          />
        </Show>
      </Show>
    </div>
  );
}
