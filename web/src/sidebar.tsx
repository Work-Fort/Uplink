// SPDX-License-Identifier: Apache-2.0
// The navigation: mailboxes, the folders of the one that is open, and the rest.
import { createMemo, createSignal, flush, For, onCleanup, Show, untrack } from 'solid-js';
import { MailboxClass, type Mailbox } from '@workfort/proto';
import type { Client } from './client';
import { COPY } from './copy';
import { on } from './events';
import { inLine } from './format';
import { Icon } from './icons';
import { readable } from './mailboxes';
import { Link, useDesk } from './nav';
import type { Place, View } from './route';
import { Avatar } from './rows';
import { Button, createAction, createList, Empty, Failure, Loading, Search, type Color } from './ui';

const PAGE = 50;
/** How many are in the sidebar itself. The others are in a menu below them. */
const INLINE = 3;

/** All mailboxes that were asked for so far. There can be thousands. */
export function createMailboxes(client: Client) {
  const first = createList(
    () => 'mailboxes',
    (page, signal) => client.mailboxes(page, signal),
    PAGE,
  );
  const [rest, setRest] = createSignal<{ items: Mailbox[]; next: string } | undefined>(undefined, { ownedWrite: true });
  const action = createAction();
  const known = createMemo(() => {
    const seen = new Map<string, Mailbox>();
    for (const m of [...(first.answer().data?.items ?? []), ...(rest()?.items ?? [])]) if (!seen.has(m.id)) seen.set(m.id, m);
    return [...seen.values()];
  });
  const next = () => rest()?.next ?? first.answer().data?.next ?? '';
  return {
    answer: first.answer,
    reload: first.reload,
    known,
    mine: createMemo(() => known().filter(readable)),
    next,
    error: action.error,
    busy: action.busy,
    /** Asks for one page after another until there are enough, or no more. */
    fill: (enough: () => boolean) =>
      action.run(async () => {
        flush(); // what was just typed or pressed counts
        while (untrack(() => !enough() && next() !== '')) {
          const got = await client.mailboxes({ token: untrack(next), size: PAGE });
          setRest({ items: [...(untrack(rest)?.items ?? []), ...got.items], next: got.next });
          flush();
        }
      }),
  };
}
type Mailboxes = ReturnType<typeof createMailboxes>;

/** What is unread is blue. What waits for a person is red. */
function Count(props: { n: number | bigint | string | undefined; color?: Color; strong?: boolean }) {
  return (
    <Show when={props.n}>
      <void-badge size="sm" class="up-count" color={props.color ?? 'info'} variant={props.strong ? 'filled' : 'outline'}>
        {String(props.n)}
      </void-badge>
    </Show>
  );
}

const UTILITIES: readonly View[] = ['quarantine', 'settings'];

const label = (m: Mailbox) => (m.mailboxClass === MailboxClass.AGENT ? `${COPY.agent}: ${inLine(m.name)}` : inLine(m.name));

function Box(props: { of: Mailbox; to: Place; current: boolean }) {
  return (
    <Link to={props.to} current={props.current && 'true'} title={props.of.addresses.join(', ')}>
      <Avatar name={props.of.name} of={props.of.id} size="sm" />
      <span class="up-label">{label(props.of)}</span>
      <Show when={props.of.sensitive}>
        <span class="up-sensitive" role="img" aria-label={COPY.sensitive} title={COPY.sensitive}>
          <Icon name="quarantine" size={14} />
        </span>
      </Show>
      <Count n={props.of.unreadCount} />
    </Link>
  );
}

interface OthersProps {
  mailboxes: Mailboxes;
  /** Those that are in the sidebar itself. */
  inline: readonly Mailbox[];
  mailbox: string;
  to: (mailbox: string) => Place;
}

const hidden = (props: Pick<OthersProps, 'mailboxes' | 'inline'>) => props.mailboxes.mine().filter((m) => !props.inline.some((i) => i.id === m.id));

/** The mailboxes that aren't in the sidebar itself, some at a time. It is there only while it is open. */
function OtherBoxes(props: OthersProps & { went?: () => void }) {
  const [query, setQuery] = createSignal('', { ownedWrite: true });
  const [limit, setLimit] = createSignal(PAGE, { ownedWrite: true });
  // The service can't search them. Someone who does may look for any of them.
  const found = createMemo(() => {
    const q = query().toLowerCase();
    return q ? props.mailboxes.mine().filter((m) => [label(m), ...m.addresses].some((t) => t.toLowerCase().includes(q))) : hidden(props);
  });
  let gone = false;
  onCleanup(() => {
    gone = true;
  });
  // Any that aren't shown yet will do, but a search goes on. Once it is closed, nothing is asked for.
  const enough = () => gone || found().length >= (query() ? limit() : limit() - PAGE + 1);
  const fill = () => props.mailboxes.fill(enough);
  queueMicrotask(() => void fill());
  return (
    <>
      <span class="up-search">
        <Icon name="search" />
        <Search
          label={COPY.findMailbox}
          placeholder={COPY.findMailbox}
          value={query()}
          onSearch={(q) => {
            setQuery(q);
            setLimit(PAGE);
            void fill();
          }}
        />
      </span>
      <div
        class="up-found"
        onClick={(e: MouseEvent) => {
          if (e.defaultPrevented) props.went?.();
        }}
      >
        <void-nav-links orientation="vertical" role="group" aria-label={COPY.others}>
          <For each={found().slice(0, limit())} keyed={(m: Mailbox) => m.id}>
            {(m) => <Box of={m()} to={props.to(m().id)} current={m().id === props.mailbox} />}
          </For>
        </void-nav-links>
        <Show when={found().length === 0}>
          <Show when={props.mailboxes.busy()} fallback={<Show when={!props.mailboxes.next()}><Empty>{COPY.noMailboxes}</Empty></Show>}>
            <Loading />
          </Show>
        </Show>
        <Failure error={props.mailboxes.error()} />
        <Show when={found().length > limit() || props.mailboxes.next()}>
          <Button
            size="sm"
            disabled={props.mailboxes.busy()}
            onPress={() => {
              setLimit((n) => n + PAGE);
              void fill();
            }}
          >
            {COPY.showMore}
          </Button>
        </Show>
      </div>
    </>
  );
}

/** The row below the mailboxes, which opens the others: beside it, or on a phone in a sheet of their own. */
function Others(props: OthersProps & { sheet: () => void }) {
  const desk = useDesk();
  const [open, setOpen] = createSignal(false, { ownedWrite: true });
  let popover: (HTMLElement & { open: boolean }) | undefined;
  const unread = () => {
    const sum = hidden(props).reduce((n, m) => n + (m.unreadCount ?? 0n), 0n);
    return sum ? `${sum}${props.mailboxes.next() ? '+' : ''}` : '';
  };
  const row = () => (
    <>
      <span class="up-label">{COPY.others}</span>
      <Count n={unread()} />
      <Icon name="more" />
    </>
  );
  return (
    <Show
      when={desk.phone()}
      fallback={
        <void-popover
          class="up-others"
          side="right"
          align="start"
          ref={(el: HTMLElement) => {
            popover = el as typeof popover;
            on('void-open', () => setOpen(true))(el);
            on('void-close', () => setOpen(false))(el);
          }}
        >
          <void-popover-trigger>
            <void-button variant="ghost" class="up-others-row">{row()}</void-button>
          </void-popover-trigger>
          <void-popover-content>
            <Show when={open()}>
              <OtherBoxes
                mailboxes={props.mailboxes}
                inline={props.inline}
                mailbox={props.mailbox}
                to={props.to}
                went={() => {
                  if (popover) popover.open = false;
                }}
              />
            </Show>
          </void-popover-content>
        </void-popover>
      }
    >
      <div class="up-others">
        <void-button variant="ghost" class="up-others-row" aria-haspopup="dialog" ref={on('void-click', () => props.sheet())}>
          {row()}
        </void-button>
      </div>
    </Show>
  );
}

/** The others on a phone, over the page. Choosing one closes it. */
export function OthersSheet(props: OthersProps & { onClose: () => void }) {
  return (
    <void-drawer side="bottom" class="up-panel" hide-close aria-label={COPY.others} prop:open={true} ref={on('void-close', () => props.onClose())}>
      <void-drawer-body>
        <OtherBoxes mailboxes={props.mailboxes} inline={props.inline} mailbox={props.mailbox} to={props.to} />
      </void-drawer-body>
    </void-drawer>
  );
}

export function Navigation(props: {
  mailboxes: Mailboxes;
  mailbox: string;
  /** The one that is open, which may not be among the first. */
  chosen?: Mailbox;
  views: readonly View[];
  view: View;
  /** How many drafts wait for review. */
  waiting?: string;
  to: (view: View, mailbox?: string) => Place;
  /** Opens the other mailboxes on a phone, given those that are here. */
  others: (inline: readonly Mailbox[]) => void;
  compose?: () => void;
}) {
  // One of the others that is opened takes the last place, and keeps it until another one does.
  const last = createMemo<Mailbox | undefined>((before) => {
    const mine = props.mailboxes.mine();
    const open = props.chosen ?? mine.find((m) => m.id === props.mailbox);
    if (!open) return before;
    return mine.slice(0, INLINE - 1).some((m) => m.id === open.id) ? before : open;
  });
  const boxes = createMemo(() => {
    const mine = props.mailboxes.mine();
    const shown = mine.slice(0, INLINE);
    const extra = last();
    if (extra && !shown.some((m) => m.id === extra.id)) shown.splice(INLINE - 1, 1, mine.find((m) => m.id === extra.id) ?? extra);
    // The list is older than the one that is open.
    return shown.map((m) => (m.id === props.chosen?.id && props.chosen.unreadCount !== undefined ? props.chosen : m));
  });
  const more = () => props.mailboxes.next() !== '' || props.mailboxes.mine().some((m) => !boxes().some((b) => b.id === m.id));
  const unread = () => boxes().find((m) => m.id === props.mailbox)?.unreadCount;
  const mail = () => !UTILITIES.includes(props.view);
  const toBox = (id: string) => props.to(mail() ? props.view : 'inbox', id);
  const links = (views: View[]) => (
    <For each={views}>
      {(v) => (
        <Link to={props.to(v)} current={props.view === v}>
          <Icon name={v} />
          <span class="up-label">{COPY.nav[v]}</span>
          <Show when={v === 'inbox'}>
            <Count n={unread()} strong />
          </Show>
          <Show when={v === 'review'}>
            <Count n={props.waiting} color="error" />
          </Show>
        </Link>
      )}
    </For>
  );
  return (
    <nav class="up-nav" aria-label={COPY.app}>
      <Show when={props.compose}>
        <Button variant="filled" onPress={() => props.compose?.()}>
          <Icon name="compose" />
          {COPY.compose}
        </Button>
      </Show>
      <Show when={boxes().length > 0 || more()}>
        <div class="up-boxes">
          <void-nav-links orientation="vertical" class="up-mailboxes" role="group" aria-label={COPY.mailbox}>
            <For each={boxes()} keyed={(m: Mailbox) => m.id}>
              {(m) => <Box of={m()} to={toBox(m().id)} current={mail() && m().id === props.mailbox} />}
            </For>
          </void-nav-links>
          <Show when={more()}>
            <Others mailboxes={props.mailboxes} inline={boxes()} mailbox={mail() ? props.mailbox : ''} to={toBox} sheet={() => props.others(boxes())} />
          </Show>
        </div>
        <void-divider />
      </Show>
      <void-nav-links orientation="vertical" class="up-folders">
        {links(props.views.filter((v) => !UTILITIES.includes(v)))}
      </void-nav-links>
      <Show when={props.views.some((v) => UTILITIES.includes(v))}>
        <span class="up-grow" />
        <void-divider />
        <void-nav-links orientation="vertical" class="up-utilities">
          {links(props.views.filter((v) => UTILITIES.includes(v)))}
        </void-nav-links>
      </Show>
    </nav>
  );
}
