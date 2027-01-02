// SPDX-License-Identifier: Apache-2.0
import { createEffect, createMemo, createSignal, onCleanup, Show, untrack } from 'solid-js';
import { DraftStatus, MailboxEventKind, type Mailbox } from '@workfort/proto';
import { APIError, type Client } from './client';
import { COPY } from './copy';
import { Compose, DraftList, Review } from './drafts';
import { Icon } from './icons';
import { createRoom, Pane } from './layout';
import { on } from './events';
import { createLive } from './live';
import { Folder, FOLDERS, Reader, SentFolder, type FolderView } from './mail';
import { readable } from './mailboxes';
import { DeskContext, type Desk } from './nav';
import { createFolds } from './priority';
import { Quarantine, Quarantined } from './quarantine';
import { createQuery } from './query';
import { NEW, parsePlace, place, placeHref, TABS, VIEWS, type Place, type Tab, type View } from './route';
import { Settings } from './settings';
import { createMailboxes, Navigation, OthersSheet } from './sidebar';
import { adoptStyle } from './style';
import { Button, Empty, Loading, Notice, Trouble } from './ui';

const isFolder = (view: View): view is FolderView => Object.hasOwn(FOLDERS, view);
/** So many drafts that wait are counted. */
const COUNTED = 100;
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
  /** The list that is shown, also under what is open: a new draft leaves the one that was there. */
  const listOf = (next: Place, before?: View): View => {
    if (next.view !== 'drafts' || next.item !== NEW) return next.view;
    return before && !fortWide(before) ? before : 'inbox';
  };
  let now = { ...first, visit: 0, list: listOf(first), listVisit: 0 };
  const [at, setAt] = createSignal(now, { ownedWrite: true });
  let visits = 0;
  // Every visit gets a new view, also of the same place. Only the list stays as it is
  // while something in it is opened or closed.
  const show = (next: Place) => {
    const list = listOf(next, now.list);
    const stays = list === now.list && (next.item !== '' || now.item !== '') && (!next.mailbox || next.mailbox === untrack(mailbox));
    now = { ...next, visit: ++visits, list, listVisit: stays ? now.listVisit : visits };
    setAt(now);
    setMenu(false);
    setOthers(undefined);
  };
  const [menu, setMenu] = createSignal(false, { ownedWrite: true });
  /** On a phone, the mailboxes that the navigation showed when the others were asked for. */
  const [others, setOthers] = createSignal<readonly Mailbox[] | undefined>(undefined, { ownedWrite: true });
  const room = createRoom();
  onCleanup(adoptStyle());
  const listeners = new Set<() => void>();
  const live = createLive(client);
  let toasts: HTMLElement | undefined;

  const desk: Desk = {
    client,
    live,
    folds: createFolds(client),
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
    close: () => desk.go(to(now.list, untrack(mailbox))),
    changed: () => {
      for (const listener of [...listeners]) listener();
    },
    onChanged(listener) {
      listeners.add(listener);
      return () => listeners.delete(listener);
    },
    senders: () => ({ answer: senders.answer(), reload: senders.reload }),
    phone: room.phone,
    menu: () => setMenu(true),
    isOpen: (view, item) => at().view === view && at().item === item,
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

  const mailboxes = createMailboxes(client);
  // The one that is shown stays, also while more are asked for.
  let last = first.mailbox;
  const mailbox = createMemo(() => {
    const found = mailboxes.mine()[0]?.id ?? '';
    return (last = at().mailbox || last || found);
  });
  const chosen = createQuery(mailbox, async (id, signal) => (id ? client.mailbox(id, signal) : undefined));
  const off = live.on([MailboxEventKind.MAILBOX_UPDATED, MailboxEventKind.DELIVERY_CREATED, MailboxEventKind.DELIVERY_UPDATED], (event) => {
    if (event) chosen.reload();
  });
  onCleanup(off);
  onCleanup(desk.onChanged(chosen.reload));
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
  const waiting = createQuery(mailbox, async (id, signal) => {
    if (!id) return '';
    const { items, next } = await client.drafts(id, DraftStatus.PENDING_REVIEW, { token: '', size: COUNTED }, signal);
    return items.length ? `${items.length}${next ? '+' : ''}` : '';
  });
  onCleanup(desk.onChanged(waiting.reload));
  onCleanup(live.on([MailboxEventKind.DRAFT_CREATED, MailboxEventKind.DRAFT_UPDATED, MailboxEventKind.DRAFT_DELETED], waiting.reload));
  const canDraft = () => (senders.answer().data?.length ?? 0) > 0;

  const providers = createQuery(() => 'providers', allowed((signal) => client.providers({ token: '', size: 1 }, signal)));
  const quarantine = createQuery(() => 'quarantine', allowed((signal) => client.quarantine({ token: '', size: 1 }, signal)));
  // It doesn't say either who may let agents send. That can differ between mailboxes,
  // so this looks for one: the mailbox that is open, or one of those that are known.
  const [sendable, setSendable] = createSignal('', { ownedWrite: true });
  let found = '';
  const candidates = createMemo(() => {
    const open = chosen.answer().data;
    const ids = [...(open ? [open] : []), ...mailboxes.known()].filter(readable).map((m: Mailbox) => m.id);
    return JSON.stringify([...new Set(ids)]);
  });
  const sending = createQuery(candidates, async (key, signal) => {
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
    return [...(mailboxes.known().some((m) => !readable(m)) ? (['mailboxes'] as const) : []), ...(may ? (['sending'] as const) : [])];
  });
  const views = () => VIEWS.filter((v) => (v === 'quarantine' ? quarantine.answer().data : v === 'settings' ? tabs().length > 0 : true));

  const to = (v: View, box = mailbox()) => place(v, { mailbox: fortWide(v) ? '' : box });
  const listKey = createMemo(() => (at().list === 'settings' ? 'settings' : JSON.stringify([at().listVisit, at().list, mailbox()])));
  const openKey = createMemo(() => {
    const { visit, view, item, reply } = at();
    const box = fortWide(view) ? '' : mailbox();
    return item && (box || view === 'quarantine') ? JSON.stringify([visit, view, box, item, reply]) : '';
  });
  const none = () => mailboxes.answer().data !== undefined && !mailbox() && !mailboxes.next();

  const list = () => {
    // Another place gets another view, so these stay as they are for this one.
    const v = untrack(at).list;
    const box = untrack(mailbox);
    if (v === 'settings') {
      return (
        <Pane title={COPY.nav.settings} padded>
          <Show when={tabs().length > 0} fallback={<Show when={providers.answer().loading || mailboxes.answer().loading || sending.answer().loading} fallback={<Notice color="warning">{COPY.denied}</Notice>}><Loading /></Show>}>
            <Settings tab={at().tab} tabs={tabs()} sending={sendable()} go={(tab) => desk.go(place('settings', { tab }))} />
          </Show>
        </Pane>
      );
    }
    if (v === 'quarantine') return <Quarantine />;
    if (!box) return <Pane title={COPY.nav[v]} padded><Show when={none()}>{<Empty>{COPY.noMailboxes}</Empty>}</Show></Pane>;
    if (v === 'sent') return <SentFolder mailbox={box} />;
    if (isFolder(v)) return <Folder mailbox={box} view={v} />;
    return <DraftList mailbox={box} view={v as 'drafts' | 'review'} />;
  };
  const opened = () => {
    const { item, reply, view: v } = untrack(at);
    if (v === 'quarantine') return <Quarantined id={item} />;
    const box = untrack(mailbox);
    if (isFolder(v)) return <Reader mailbox={box} view={v} delivery={item} canDraft={canDraft()} />;
    if (v === 'review') return <Review mailbox={box} id={item} canDraft={canDraft()} />;
    return <Compose mailbox={box} id={item} reply={reply} senders={desk.senders} />;
  };
  const compose = () => desk.go(place('drafts', { mailbox: mailbox(), item: NEW }));
  const navigation = () => (
    <Navigation
      mailboxes={mailboxes}
      mailbox={mailbox()}
      chosen={chosen.answer().data}
      views={views()}
      view={at().list}
      waiting={waiting.answer().data}
      to={to}
      others={(inline) => {
        setMenu(false);
        setOthers(inline);
      }}
      compose={canDraft() ? compose : undefined}
    />
  );

  return (
    <DeskContext value={desk}>
      <div
        class="uplink"
        data-size={room.size()}
        ref={room.fill}
      >
        <Show when={!room.phone()}>
          <void-sidebar aria-label={COPY.app}>
            <div class="up-brand">{COPY.app}</div>
            {navigation()}
          </void-sidebar>
        </Show>
        <section class="up-pane" inert={room.phone() && openKey() !== ''}>
          <Show when={live.lost() || mailboxes.answer().error}>
            <div class="up-note">
              <Show when={live.lost()}>
                <void-alert color="warning">
                  <void-alert-description>{COPY.reconnecting}</void-alert-description>
                </void-alert>
              </Show>
              <Trouble answer={mailboxes.answer()} reload={mailboxes.reload} />
            </div>
          </Show>
          <Show when={listKey()} keyed>
            {(_: string) => list()}
          </Show>
          <Show when={room.phone() && canDraft() && !fortWide(at().list)}>
            <div class="up-float">
              <Button variant="filled" onPress={compose}>
                <Icon name="compose" />
                {COPY.compose}
              </Button>
            </div>
          </Show>
        </section>
        <Show when={openKey()} keyed>
          {(_: string) => opened()}
        </Show>
        <Show when={room.phone() && menu()}>
          <void-drawer side="start" size="sm" class="up-drawer" prop:open={true} ref={on('void-close', () => setMenu(false))}>
            <void-drawer-title>{COPY.app}</void-drawer-title>
            <void-drawer-body>{navigation()}</void-drawer-body>
          </void-drawer>
        </Show>
        <Show when={room.phone() && others()}>
          {(inline) => (
            <OthersSheet
              mailboxes={mailboxes}
              inline={inline()}
              mailbox={fortWide(at().list) ? '' : mailbox()}
              to={(id) => to(fortWide(at().list) ? 'inbox' : at().list, id)}
              onClose={() => setOthers(undefined)}
            />
          )}
        </Show>
        <void-toast-container
          placement="bottom-right"
          ref={(el: HTMLElement) => {
            toasts = el;
          }}
        />
      </div>
    </DeskContext>
  );
}
