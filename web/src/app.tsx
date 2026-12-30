// SPDX-License-Identifier: Apache-2.0
import { createEffect, createMemo, createSignal, For, onCleanup, Show, untrack } from 'solid-js';
import { MailboxEventKind, type Mailbox } from '@workfort/proto';
import { APIError, type Client } from './client';
import { COPY } from './copy';
import { Composer, DraftList, Review } from './drafts';
import { createLive } from './live';
import { Folder, FOLDERS, Reader, type FolderView } from './mail';
import { MailboxPicker, ofAgent, readable } from './mailboxes';
import { DeskContext, Link, type Desk } from './nav';
import { Quarantine } from './quarantine';
import { createQuery } from './query';
import { IN_ROW, NEW, parsePlace, place, placeHref, TABS, VIEWS, type Place, type Tab, type View } from './route';
import { Settings } from './settings';
import { Button, createList, Empty, Loading, Menu, Notice, Trouble } from './ui';

const isFolder = (view: View): view is FolderView => Object.hasOwn(FOLDERS, view);
const fortWide = (view: View): boolean => view === 'quarantine' || view === 'settings';

/** Whether the service lets the caller do this. An answer other than no isn't known to be one. */
const allowed = (ask: (signal: AbortSignal) => Promise<unknown>) => async (_: string, signal: AbortSignal) => {
  try {
    await ask(signal);
    return true;
  } catch (err) {
    if (err instanceof APIError && err.status === 403) return false;
    throw err;
  }
};

export function App(props: { client: Client; fort?: string; route?: string }) {
  const client = props.client;
  const first = parsePlace(props.route);
  const [at, setAt] = createSignal<Place & { visit: number }>({ ...first, visit: 0 }, { ownedWrite: true });
  let visits = 0;
  // Every visit gets a new view, also of the same place.
  const show = (next: Place) => setAt({ ...next, visit: ++visits });
  const live = createLive(client);
  let toasts: HTMLElement | undefined;

  const desk: Desk = {
    client,
    live,
    href: (to) => placeHref(props.fort, to),
    go(next) {
      show(next);
      window.history.pushState(null, '', desk.href(next));
    },
    toast(text) {
      const toast = document.createElement('void-toast');
      const description = document.createElement('void-toast-description');
      description.textContent = text;
      toast.append(description);
      toasts?.append(toast);
    },
  };

  const home = `${props.fort ? `/forts/${encodeURIComponent(props.fort)}` : ''}/uplink`;
  const onPop = () => {
    const { pathname, search } = window.location;
    if (pathname === home || pathname.startsWith(`${home}/`)) show(parsePlace(pathname + search));
  };
  const onDeepLink = (e: Event) => {
    const { serviceRoute, path } = (e as CustomEvent<{ serviceRoute?: string; path?: string }>).detail ?? {};
    if (serviceRoute === '/uplink' && path) show(parsePlace(path));
  };
  window.addEventListener('popstate', onPop);
  window.addEventListener('workfort:deep-link', onDeepLink);
  onCleanup(() => {
    window.removeEventListener('popstate', onPop);
    window.removeEventListener('workfort:deep-link', onDeepLink);
    live.follow('');
  });

  const mailboxes = createList(
    () => 'mailboxes',
    (page, signal) => client.mailboxes(page, signal),
    50,
  );
  // The one that is shown stays, also while the picker turns its pages.
  let last = first.mailbox;
  const mailbox = createMemo(() => {
    const found = mailboxes.answer().data?.items.find(readable)?.id ?? '';
    return (last = at().mailbox || last || found);
  });
  const chosen = createQuery(mailbox, async (id, signal) => (id ? client.mailbox(id, signal) : undefined));
  const off = live.on([MailboxEventKind.MAILBOX_UPDATED, MailboxEventKind.DELIVERY_CREATED, MailboxEventKind.DELIVERY_UPDATED], (event) => {
    if (event) chosen.reload();
  });
  onCleanup(off);
  createEffect(mailbox, (id) => live.follow(id));

  // Those that it can send from now. None: the caller doesn't write here.
  const senders = createQuery(mailbox, async (id, signal) => {
    if (!id) return [];
    try {
      return (await client.senders(id, { token: '', size: 100 }, signal)).items.filter((s) => s.verified && s.enabled);
    } catch (err) {
      if (err instanceof APIError && (err.status === 403 || err.status === 404)) return [];
      throw err;
    }
  });
  const canDraft = () => (senders.answer().data?.length ?? 0) > 0;

  const providers = createQuery(() => 'providers', allowed((signal) => client.providers({ token: '', size: 1 }, signal)));
  const quarantine = createQuery(() => 'quarantine', allowed((signal) => client.quarantine({ token: '', size: 1 }, signal)));
  // It doesn't say either who may let agents send. That can differ between mailboxes,
  // so this looks for one: the mailbox that is open, or one on this page of the picker.
  const [sendable, setSendable] = createSignal('', { ownedWrite: true });
  let found = '';
  const agents = createMemo(() => {
    const open = chosen.answer().data;
    const ids = [...(open ? [open] : []), ...(mailboxes.answer().data?.items ?? [])].filter(ofAgent).map((m: Mailbox) => m.id);
    return JSON.stringify([...new Set(ids)]);
  });
  const sending = createQuery(agents, async (key, signal) => {
    const ids = JSON.parse(key) as string[];
    const may = async (id: string) => {
      try {
        await client.authorizations(id, { token: '', size: 1 }, signal);
        return true;
      } catch (err) {
        if (err instanceof APIError && (err.status === 403 || err.status === 404)) return false;
        throw err;
      }
    };
    for (let i = 0; !found && i < ids.length; i += 5) {
      const some = ids.slice(i, i + 5);
      const answers = await Promise.all(some.map(may));
      found = some.find((_, n) => answers[n]) ?? '';
    }
    setSendable(found); // it stays while other mailboxes are looked at
  });
  /** The service doesn't say who manages mailboxes, except of those that they can't read. */
  const tabs = createMemo<readonly Tab[]>(() => {
    const may = sendable() !== '';
    if (providers.answer().data) return TABS.filter((t) => t !== 'sending' || may);
    return [...(mailboxes.answer().data?.items.some((m) => !readable(m)) ? (['mailboxes'] as const) : []), ...(may ? (['sending'] as const) : [])];
  });
  const views = () => VIEWS.filter((v) => (v === 'quarantine' ? quarantine.answer().data : v === 'settings' ? tabs().length > 0 : true));

  const view = () => at().view;
  const to = (v: View) => place(v, { mailbox: fortWide(v) ? '' : mailbox() });
  const key = createMemo(() => {
    const { visit, item, reply } = at();
    return view() === 'settings' ? 'settings' : JSON.stringify([visit, view(), mailbox(), item, reply]);
  });
  const none = () => {
    const data = mailboxes.answer().data;
    return !mailbox() && data !== undefined && !data.next && !data.items.some(readable);
  };

  const main = () => {
    // Another place gets another view, so these stay as they are for this one.
    const { item, reply, view: v } = untrack(at);
    const box = untrack(mailbox);
    if (v === 'settings') {
      return (
        <Show when={tabs().length > 0} fallback={<Show when={providers.answer().loading || mailboxes.answer().loading || sending.answer().loading} fallback={<Notice color="warning">{COPY.denied}</Notice>}><Loading /></Show>}>
          <Settings tab={at().tab} tabs={tabs()} sending={sendable()} go={(tab) => desk.go(place('settings', { tab }))} />
        </Show>
      );
    }
    if (v === 'quarantine') return <Quarantine />;
    if (!box) return <Show when={none()}>{<Empty>{COPY.noMailboxes}</Empty>}</Show>;
    if (isFolder(v)) return item ? <Reader mailbox={box} view={v} delivery={item} canDraft={canDraft()} /> : <Folder mailbox={box} view={v} />;
    if (!item) return <DraftList mailbox={box} view={v as 'drafts' | 'review'} />;
    if (v === 'review') return <Review mailbox={box} id={item} canDraft={canDraft()} />;
    return (
      <>
        <Trouble answer={senders.answer()} reload={senders.reload} />
        <Show when={senders.answer().data} fallback={<Loading />}>
          <Composer mailbox={box} id={item} reply={reply} senders={senders.answer().data!} />
        </Show>
      </>
    );
  };

  return (
    <DeskContext value={desk}>
      <void-page width="wide">
        <void-page-head>
          <h1>{COPY.app}</h1>
          <Show when={canDraft()}>
            <void-actions>
              <Button variant="filled" onPress={() => desk.go(place('drafts', { mailbox: mailbox(), item: NEW }))}>
                {COPY.compose}
              </Button>
            </void-actions>
          </Show>
        </void-page-head>
        <Show when={live.lost()}>
          <void-alert color="warning">
            <void-alert-description>{COPY.reconnecting}</void-alert-description>
          </void-alert>
        </Show>
        <Trouble answer={mailboxes.answer()} reload={mailboxes.reload} />
        <Show when={!fortWide(view()) && (mailbox() !== '' || mailboxes.pages() > 1)}>
          <MailboxPicker
            list={mailboxes}
            value={mailbox()}
            chosen={chosen.answer().data}
            only={readable}
            onChange={(id) => desk.go(place(view(), { mailbox: id }))}
          />
        </Show>
        <nav aria-label={COPY.app}>
          <void-cluster>
            <void-nav-links>
              <For each={views().slice(0, IN_ROW)}>
                {(v) => (
                  <Link to={to(v)} current={view() === v}>
                    {COPY.nav[v]}
                  </Link>
                )}
              </For>
            </void-nav-links>
            <Menu
              label={COPY.moreViews}
              current={view()}
              items={views()
                .slice(IN_ROW)
                .map((v) => ({ value: v, label: COPY.nav[v], run: () => desk.go(to(v)) }))}
            />
          </void-cluster>
        </nav>
        <Show when={key()} keyed>
          {(_: string) => main()}
        </Show>
        <void-toast-container
          placement="bottom-right"
          ref={(el: HTMLElement) => {
            toasts = el;
          }}
        />
      </void-page>
    </DeskContext>
  );
}
