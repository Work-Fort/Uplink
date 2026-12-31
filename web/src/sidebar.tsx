// SPDX-License-Identifier: Apache-2.0
// The navigation: mailboxes, the folders of the one that is open, and the rest.
import { createMemo, createSignal, For, Show } from 'solid-js';
import { MailboxClass, type Mailbox } from '@workfort/proto';
import type { Client } from './client';
import { COPY } from './copy';
import { inLine } from './format';
import { Icon } from './icons';
import { readable } from './mailboxes';
import { Link } from './nav';
import type { Place, View } from './route';
import { Avatar } from './rows';
import { Button, createAction, createList, Failure } from './ui';

const PAGE = 50;
/** How many are shown before someone asks for more. */
const FEW = 8;

/** All mailboxes that were asked for so far. There can be thousands. */
export function createMailboxes(client: Client) {
  const first = createList(
    () => 'mailboxes',
    (page, signal) => client.mailboxes(page, signal),
    PAGE,
  );
  const [rest, setRest] = createSignal<{ items: Mailbox[]; next: string } | undefined>(undefined, { ownedWrite: true });
  const [limit, setLimit] = createSignal(FEW, { ownedWrite: true });
  const action = createAction();
  const known = createMemo(() => {
    const seen = new Map<string, Mailbox>();
    for (const m of [...(first.answer().data?.items ?? []), ...(rest()?.items ?? [])]) if (!seen.has(m.id)) seen.set(m.id, m);
    return [...seen.values()];
  });
  const mine = createMemo(() => known().filter(readable));
  const next = () => rest()?.next ?? first.answer().data?.next ?? '';
  return {
    answer: first.answer,
    reload: first.reload,
    known,
    mine,
    next,
    error: action.error,
    busy: action.busy,
    shown: () => mine().slice(0, limit()),
    more: () => mine().length > limit() || next() !== '',
    async showMore() {
      const upTo = limit() + PAGE;
      const token = next();
      if (mine().length < upTo && token) {
        const before = rest()?.items ?? [];
        const done = await action.run(async () => {
          const got = await client.mailboxes({ token, size: PAGE });
          setRest({ items: [...before, ...got.items], next: got.next });
        });
        if (!done) return;
      }
      setLimit(upTo);
    },
  };
}

function Count(props: { n: number | bigint | string | undefined; strong?: boolean }) {
  return (
    <Show when={props.n}>
      <void-badge size="sm" class="up-count" color={props.strong ? 'info' : 'default'} variant={props.strong ? 'filled' : 'outline'}>
        {String(props.n)}
      </void-badge>
    </Show>
  );
}

const UTILITIES: readonly View[] = ['quarantine', 'settings'];

export function Navigation(props: {
  mailboxes: ReturnType<typeof createMailboxes>;
  mailbox: string;
  /** The one that is open, which may not be among the first. */
  chosen?: Mailbox;
  views: readonly View[];
  view: View;
  /** How many drafts wait for review. */
  waiting?: string;
  to: (view: View, mailbox?: string) => Place;
  compose?: () => void;
}) {
  const boxes = () => {
    const shown = props.mailboxes.shown();
    const chosen = props.chosen;
    // The list is older than the one that is open.
    if (chosen && !shown.some((m) => m.id === chosen.id)) return [chosen, ...shown];
    return shown.map((m) => (m.id === chosen?.id && chosen.unreadCount !== undefined ? chosen : m));
  };
  const unread = () => boxes().find((m) => m.id === props.mailbox)?.unreadCount;
  const label = (m: Mailbox) => (m.mailboxClass === MailboxClass.AGENT ? `${COPY.agent}: ${inLine(m.name)}` : inLine(m.name));
  const mail = () => !UTILITIES.includes(props.view);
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
            <Count n={props.waiting} />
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
      <Show when={boxes().length > 0 || props.mailboxes.more()}>
        <div class="up-boxes">
          <void-nav-links orientation="vertical" class="up-mailboxes" role="group" aria-label={COPY.mailbox}>
            <For each={boxes()} keyed={(m: Mailbox) => m.id}>
              {(m) => (
                <Link to={props.to(mail() ? props.view : 'inbox', m().id)} current={mail() && m().id === props.mailbox && 'true'} title={m().addresses.join(', ')}>
                  <Avatar name={m().name} of={m().id} size="sm" />
                  <span class="up-label">{label(m())}</span>
                  <Show when={m().sensitive}>
                    <span class="up-sensitive" role="img" aria-label={COPY.sensitive} title={COPY.sensitive}>
                      <Icon name="quarantine" size={14} />
                    </span>
                  </Show>
                  <Count n={m().unreadCount} />
                </Link>
              )}
            </For>
          </void-nav-links>
          <Failure error={props.mailboxes.error()} />
          <Show when={props.mailboxes.more()}>
            <Button size="sm" disabled={props.mailboxes.busy()} onPress={() => void props.mailboxes.showMore()}>
              {COPY.showMore}
            </Button>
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
