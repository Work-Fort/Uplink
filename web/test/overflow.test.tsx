// SPDX-License-Identifier: Apache-2.0
// Rows of at most four controls, and the menus with the rest. The real menus and
// tabs are loaded here, so that they open and answer to keys. jsdom can't run the
// fields and dialogs.
import '@voidable/ui/components/button';
import '@voidable/ui/components/collapsible';
import '@voidable/ui/components/dropdown-menu';
import '@voidable/ui/components/popover';
import '@voidable/ui/components/tabs';
import '@voidable/ui/components/toggle';
import '@voidable/ui/components/toolbar';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { mount, unmount } from '../src/index';

const files = import.meta.glob<any>('../public/**/*.json', { eager: true, import: 'default' });
const read = (file: string) => files[`../public/${file}`];
const declared = read('mfe-verify.json') as { fixtures: { path: string; status?: number; file: string }[] };
const fixture = (file: string) => structuredClone(read(`mfe-verify/fixtures/${file}.json`));

const BOX = '/mailboxes/mbx_support';
const MESSAGE = `${BOX}/deliveries/dlv_order`;
const DRAFT = `${BOX}/drafts/drf_mine`;
const MOST = 4;

let el: HTMLElement;
let calls: { method: string; path: string; body: any }[];
/** What a test answers instead of a fixture, by method and path: a body, a status, or what makes a body of the query. */
let instead: Record<string, unknown>;

/** What the service keeps for the person. */
let kept: { folded_priority_sections?: string[] };
function preferences(method: string, body: typeof kept) {
  if (method === 'PUT') kept = body;
  return kept;
}

beforeEach(() => {
  kept = {};
  el = document.body.appendChild(document.createElement('div'));
  calls = [];
  instead = {};
  vi.stubGlobal('fetch', async (url: string, init: RequestInit) => {
    const path = url.slice('/v1'.length);
    const method = init.method!;
    calls.push({ method, path, body: typeof init.body === 'string' ? JSON.parse(init.body) : undefined });
    const bare = path.split('?')[0]!;
    const known = declared.fixtures.find((f) => f.path === url) ?? declared.fixtures.find((f) => f.path === `/v1${bare}`);
    const said = instead[`${method} ${bare}`] ?? (bare === '/preferences' ? preferences(method, calls.at(-1)!.body) : undefined);
    if (typeof said === 'function') return new Response(JSON.stringify(said(new URLSearchParams(path.split('?')[1]))));
    if (typeof said === 'number') return new Response(said === 204 ? null : JSON.stringify({ status: said, code: 'refused' }), { status: said });
    if (said) return new Response(JSON.stringify(said));
    if (method !== 'GET' || !known) return new Response(JSON.stringify({ status: 404, code: 'not_found' }), { status: 404 });
    return new Response(JSON.stringify(read(`mfe-verify/fixtures/${known.file}`)), { status: known.status ?? 200 });
  });
});

afterEach(() => {
  unmount(el);
  el.remove();
  vi.unstubAllGlobals();
  window.history.replaceState(null, '', '/');
});

/** Shows an address, once what the caller may do is known too. */
async function open(route: string, ready: string, navigation = true) {
  unmount(el);
  mount(el, { apiBase: '', connected: true, route: `/uplink${route}` });
  await vi.waitFor(() => {
    expect(el.querySelector(ready), ready).not.toBeNull();
    if (navigation) expect(el.querySelector('.up-utilities a, .up-folders a')).not.toBeNull();
  });
  await settle();
}
/** Waits until a frame passes in which nothing on the page changes: answers and what a closed menu runs come before it. */
const settle = () =>
  vi.waitFor(
    async () => {
      const before = el.innerHTML;
      await new Promise((done) => requestAnimationFrame(done));
      expect(el.innerHTML === before, 'the page is still changing').toBe(true);
    },
    { timeout: 5_000, interval: 5 },
  );

const name = (e: Element) => e.getAttribute('aria-label') ?? e.textContent!.trim();
const trigger = (label: string) =>
  [...el.querySelectorAll<HTMLElement>('void-dropdown-menu-trigger > void-button')].find((b) => name(b) === label || name(b).startsWith(`${label}: `));
const menu = (label: string) => trigger(label)?.closest('void-dropdown-menu') as (HTMLElement & { open: boolean }) | undefined;
const items = (label: string) => [...menu(label)!.querySelectorAll<HTMLElement>('void-dropdown-menu-item')];
const labels = (label: string) => items(label).map((i) => i.textContent!.trim());
const key = (on: Element, k: string) => on.dispatchEvent(new KeyboardEvent('keydown', { key: k, bubbles: true, cancelable: true, composed: true }));

/** Opens a menu and chooses an item, as a mouse does. */
async function click(label: string, item: string) {
  trigger(label)!.click();
  await vi.waitFor(() => expect(menu(label)!.open).toBe(true));
  items(label).find((i) => i.textContent!.trim() === item)!.click();
  await settle();
}
/** The same with keys alone. */
async function type(label: string, item: string) {
  trigger(label)!.focus();
  key(trigger(label)!, 'ArrowDown');
  await vi.waitFor(() => expect(items(label)[0]).toBe(document.activeElement));
  for (let i = 0; document.activeElement!.textContent!.trim() !== item; i++) {
    expect(i, `${item} is in the menu`).toBeLessThan(items(label).length);
    key(document.activeElement!, 'ArrowDown');
    await settle();
  }
  key(document.activeElement!, 'Enter');
  await settle();
}

const CONTROLS = 'void-button, void-toggle, a, select, void-input, void-segmented-control, void-tabs-trigger, void-collapsible-trigger, void-switch, void-checkbox';
/** What can be pressed in a row while its menus are closed. */
const controls = (row: Element) => [...row.querySelectorAll(CONTROLS)].filter((c) => !c.closest('void-dropdown-menu-content'));
// The navigation isn't one: it is a column, with one link in each row.
const rows = () => [...el.querySelectorAll('header, footer, void-toolbar, .up-head, .up-mail, .up-attach, .up-mailboxes > a, .up-folders > a, .up-utilities > a, void-actions, void-dialog-actions, void-alert-actions, void-tabs-list')];
/** The row of tabs with the menu next to it. */
const tabRow = () => [...controls(el.querySelector('void-tabs-list')!), trigger('More settings')!];
const texts = (of: Element[]) => of.map((e) => e.textContent!.trim());
/** What they are called: some are only a picture. */
const names = (of: Element[]) => of.map(name);
const primary = () => names([...trigger('More actions')!.closest('void-actions')!.querySelectorAll('void-button')]);
const patches = () => calls.filter((c) => c.method === 'PATCH').map((c) => c.body);
const place = () => window.location.pathname + window.location.search;

const narrow = () => {
  expect(rows().length).toBeGreaterThan(0);
  for (const row of rows()) expect(controls(row).length, row.outerHTML).toBeLessThanOrEqual(MOST);
};

it('max four controls per action row across views', async () => {
  await open(`${BOX}/inbox/dlv_order`, 'h2', false);
  narrow();
  expect(primary()).toEqual(['Reply', 'Archive', 'More actions']);
  expect(name(trigger('More actions')!)).toBe('More actions');
  expect(names(controls(el.querySelector('.up-sheet header')!))).toEqual(['Reply', 'Archive', 'More actions', 'Close']);
  el.querySelector<HTMLElement>('.up-sheet header void-button')!.click(); // Reply
  await vi.waitFor(() => expect(el.querySelector('.up-reply .up-editor')).not.toBeNull());
  narrow();

  await open(`${BOX}/drafts/drf_mine`, '.up-editor');
  narrow();
  expect(primary()).toEqual(['Send message', 'Save draft', 'More actions']);
  expect(trigger('More actions')).toBeDefined();

  for (const tab of ['providers', 'domains', 'senders', 'mailboxes', 'suppressions', 'sending']) {
    await open(`/settings?tab=${tab}`, 'table');
    narrow();
    expect(texts(tabRow().slice(0, -1))).toEqual(['Providers', 'Domains']);
    expect(trigger('More settings')).toBeDefined();
  }
  for (const [route, ready] of [['/quarantine', 'table'], ['/quarantine/qrt_1', 'h2'], [`${BOX}/inbox`, '.up-mail'], [`${BOX}/sent`, '.up-mail'], [`${BOX}/drafts`, '.up-mail'], [`${BOX}/review/drf_answer`, 'h2']] as const) {
    await open(route, ready);
    narrow();
  }
  vi.stubGlobal('innerWidth', 390);
  for (const [route, ready] of [[`${BOX}/inbox`, '.up-mail'], [`${BOX}/sent`, '.up-mail'], [`${BOX}/inbox/dlv_order`, 'h2'], [`${BOX}/drafts/new`, '.up-editor'], ['/quarantine/qrt_1', 'h2'], ['/settings', 'table']] as const) {
    await open(route, ready, false);
    narrow();
  }
}, 30_000); // it opens every view, one after the other

it('reprocesses a quarantined message from the menu on a phone', async () => {
  instead['POST /quarantine/qrt_1/reprocess'] = { quarantine_id: 'qrt_1', outcome: 'REPROCESS_OUTCOME_REPROCESSED' };
  vi.stubGlobal('innerWidth', 390);
  await open('/quarantine/qrt_1', 'h2', false);
  expect(names(controls(el.querySelector('.up-sheet header')!))).toEqual(['Back', 'Release to mailbox', 'More actions']);
  expect(labels('More actions')).toEqual(['Reprocess', 'Discard']);
  await click('More actions', 'Reprocess');
  expect(calls.filter((c) => c.method === 'POST').map((c) => c.path)).toEqual(['/quarantine/qrt_1/reprocess']);
  expect(place()).toBe('/uplink/quarantine');
});

describe('reader overflow menu actions remain reachable', () => {
  const show = (more: object = {}) => {
    instead[`GET ${MESSAGE}`] = { ...fixture('delivery'), ...more };
    instead[`PATCH ${MESSAGE}`] = fixture('delivery');
    return open(`${BOX}/inbox/dlv_order`, 'h2');
  };

  it.each([
    ['a click', click],
    ['keys', type],
  ])('with %s', async (_, choose) => {
    await show({ is_read: false, is_starred: false, is_important: false });
    expect(labels('More actions')).toEqual(['Mark read', 'Star', 'Mark important', 'Move to trash']);
    await choose('More actions', 'Mark read');
    await choose('More actions', 'Star');
    expect(patches()).toEqual([
      { expected_revision: '1', is_read: true },
      { expected_revision: '1', is_starred: true },
    ]);
    await choose('More actions', 'Move to trash');
    expect(patches().at(-1)).toEqual({ expected_revision: '1', folder: 'DELIVERY_FOLDER_TRASH' });
    expect(place()).toBe(`/uplink${BOX}/inbox`);
  });

  it('with the opposite of what it is already', async () => {
    await show({ is_read: true, is_starred: true });
    expect(labels('More actions')).toEqual(['Mark unread', 'Unstar', 'Mark not important', 'Move to trash']);
    await click('More actions', 'Mark unread');
    await click('More actions', 'Unstar');
    expect(patches()).toEqual([
      { expected_revision: '1', is_read: false },
      { expected_revision: '1', is_starred: false },
    ]);
  });

  it.each([
    ['INBOX', 'INBOUND', 'Archive', ['Move to trash']],
    ['ARCHIVE', 'INBOUND', 'Move to inbox', ['Move to trash']],
    ['TRASH', 'INBOUND', 'Move to inbox', ['Archive']],
    ['SENT', 'OUTBOUND', 'Archive', ['Move to trash']],
    ['ARCHIVE', 'OUTBOUND', undefined, ['Move to trash']],
  ])('from %s when it is %s', async (folder, direction, first, rest) => {
    await show({ folder: `DELIVERY_FOLDER_${folder}`, direction: `MAIL_DIRECTION_${direction}` });
    expect(primary()).toEqual(['Reply', ...(first ? [first] : []), 'More actions']);
    expect(labels('More actions').slice(3)).toEqual(rest);
    const last = items('More actions').at(-1) as HTMLElement & { destructive: boolean };
    expect(last.destructive).toBe(folder !== 'TRASH');
    if (folder !== 'TRASH') return;
    await click('More actions', 'Archive');
    expect(patches()).toEqual([{ expected_revision: '1', folder: 'DELIVERY_FOLDER_ARCHIVE' }]);
  });
});

it('priority inbox shows three collapsible sections without duplicating starred important unread mail', async () => {
  const [one] = fixture('deliveries').deliveries;
  const mail = (id: string, unread: boolean, starred: boolean, important?: boolean) => ({ ...one, id, subject: id, is_read: !unread, is_starred: starred, is_important: important });
  let all = [
    mail('all three', true, true, true),
    mail('important and new', true, false, true),
    mail('important and read', false, false, true),
    mail('starred and new', true, true, false),
    mail('starred, important and read', false, true, true),
    mail('new', true, false, false),
    mail('from an older server', true, false),
  ];
  instead[`GET ${BOX}/deliveries`] = (q: URLSearchParams) => ({
    deliveries: all.filter((d) => (!q.has('unread_only') || !d.is_read) && (!q.has('starred_only') || d.is_starred) && (!q.has('important_only') || d.is_important)),
  });
  const sections = () => [...el.querySelectorAll<HTMLElement & { open: boolean }>('.up-section')];
  const shown = () => sections().map((s) => [s.querySelector('void-collapsible-trigger')!.textContent, ...texts([...s.querySelectorAll('.up-what')])]);

  await open(`${BOX}/inbox`, '.up-section');
  const filters = el.querySelector<HTMLElement & { value: string }>('.up-pane void-segmented-control')!;
  expect([filters.value, ...texts([...filters.children])]).toEqual(['priority', 'Priority', 'Unread', 'All']);
  expect(shown()).toEqual([
    ['Important and unread2', 'all three', 'important and new'],
    ['Starred2', 'starred and new', 'starred, important and read'],
    ['Everything else3', 'important and read', 'new', 'from an older server'],
  ]);
  narrow();

  // Each closes by itself, and stays so when the list is read again.
  expect(sections().map((s) => s.open)).toEqual([true, true, true]);
  sections()[1]!.querySelector<HTMLElement>('void-collapsible-trigger')!.click();
  await settle();
  expect(sections().map((s) => s.open)).toEqual([true, false, true]);

  // It stays where it was while it is open, and once it is read and left, what has a
  // star is with the starred ones.
  instead[`GET ${BOX}/deliveries/all%20three`] = { ...fixture('delivery'), id: 'all three', is_read: false, is_important: true };
  instead[`PATCH ${BOX}/deliveries/all%20three`] = fixture('delivery');
  [...el.querySelectorAll<HTMLElement>('.up-what')].find((a) => a.textContent === 'all three')!.click();
  await vi.waitFor(() => expect(trigger('More actions')).toBeDefined());
  await settle();
  narrow();
  expect(primary()).toEqual(['Reply', 'Archive', 'More actions']);
  expect(labels('More actions')).toEqual(['Mark read', 'Unstar', 'Mark not important', 'Move to trash']);
  all = all.map((d) => (d.id === 'all three' ? { ...d, is_read: true } : d));
  await click('More actions', 'Mark read');
  expect(shown().map((s) => s.slice(0, 3))).toEqual([
    ['Important and unread2', 'all three', 'important and new'],
    ['Starred2', 'starred and new', 'starred, important and read'],
    ['Everything else3', 'important and read', 'new'],
  ]);
  expect(el.querySelector('.up-mail')!.classList.contains('up-unread')).toBe(false);
  expect(patches().at(-1)).toEqual({ expected_revision: '1', is_read: true });
  await click('More actions', 'Mark not important');
  expect(patches().at(-1)).toEqual({ expected_revision: '1', is_important: false });
  const close = [...el.querySelectorAll<HTMLElement>('.up-sheet header void-button')].find((b) => name(b) === 'Close')!;
  close.click();
  await settle();
  expect(shown().map((s) => s.slice(0, 2))).toEqual([
    ['Important and unread1', 'important and new'],
    ['Starred3', 'all three'],
    ['Everything else3', 'important and read'],
  ]);
  expect(sections().map((s) => s.open)).toEqual([true, false, true]);

  instead[`GET ${BOX}/deliveries/all%20three`] = { ...fixture('delivery'), id: 'all three', is_important: false };
  await open(`${BOX}/inbox/all%20three`, 'h2');
  expect(labels('More actions')).toContain('Mark important');
  await click('More actions', 'Mark important');
  expect(patches().at(-1)).toEqual({ expected_revision: '1', is_important: true });

  // Other folders are one list, as before.
  await open(`${BOX}/archive`, '.up-mail');
  expect(sections()).toHaveLength(0);
  expect(texts([...el.querySelector('.up-pane void-segmented-control')!.children])).toEqual(['All', 'Unread', 'Starred']);
  vi.stubGlobal('innerWidth', 390);
  await open(`${BOX}/inbox`, '.up-section', false);
  expect(shown().map(([name]) => name)).toEqual(['Important and unread1', 'Starred3', 'Everything else3']);
  narrow();
});

it('priority inbox hides empty sections, and remembers which are folded', async () => {
  const [one] = fixture('deliveries').deliveries;
  const mail = (id: string, important: boolean) => ({ ...one, id, subject: id, is_read: false, is_starred: false, is_important: important });
  let all = [mail('first', true), mail('last', false)];
  instead[`GET ${BOX}/deliveries`] = (q: URLSearchParams) => ({ deliveries: all.filter((d) => !q.has('starred_only') && (!q.has('important_only') || d.is_important)) });
  const sections = () => [...el.querySelectorAll<HTMLElement & { open: boolean }>('.up-section')].map((s) => [s.querySelector('void-collapsible-trigger')!.textContent, s.open]);
  const fold = async (n: number) => {
    el.querySelectorAll<HTMLElement>('.up-section > void-collapsible-trigger')[n]!.click();
    await settle();
  };
  await open(`${BOX}/inbox`, '.up-section');
  expect(sections()).toEqual([['Important and unread1', true], ['Everything else1', true]]);
  await fold(0);
  await fold(1);
  await fold(1);
  await open(`${BOX}/inbox`, '.up-section');
  expect(sections()).toEqual([['Important and unread1', false], ['Everything else1', true]]);

  // Also when the section was away in between.
  all = [mail('last', false)];
  await open(`${BOX}/inbox`, '.up-section');
  expect(sections()).toEqual([['Everything else1', true]]);
  all = [mail('first', true)];
  await open(`${BOX}/inbox`, '.up-section');
  expect(sections()).toEqual([['Important and unread1', false]]);
  await fold(0);
  await open(`${BOX}/inbox`, '.up-section');
  expect(sections()).toEqual([['Important and unread1', true]]);

  // All of them go along each time, and only when something changed.
  const [IMPORTANT, STARRED, REST] = ['IMPORTANT', 'STARRED', 'REST'].map((s) => `PRIORITY_INBOX_SECTION_${s}`) as [string, string, string];
  const puts = () => calls.filter((c) => c.method === 'PUT').map((c) => [c.path, c.body.folded_priority_sections ?? []]);
  expect(puts()).toEqual([[IMPORTANT], [IMPORTANT, REST], [IMPORTANT], []].map((folded) => ['/preferences', folded]));

  // What was folded on another device is folded here.
  all = [mail('first', true), mail('last', false)];
  kept = { folded_priority_sections: [REST, STARRED] };
  await open(`${BOX}/inbox`, '.up-section');
  expect(sections()).toEqual([['Important and unread1', true], ['Everything else1', false]]);
  expect(puts()).toHaveLength(4);

  // When the service doesn't say, nothing is folded, and it still folds here.
  calls = [];
  instead['GET /preferences'] = 503;
  await open(`${BOX}/inbox`, '.up-section');
  expect(sections()).toEqual([['Important and unread1', true], ['Everything else1', true]]);
  await fold(0);
  expect(sections()).toEqual([['Important and unread1', false], ['Everything else1', true]]);
  // Nothing was saved over what isn't known.
  expect(puts()).toEqual([]);

  // Once it answers, what was folded here goes along with what was folded there.
  delete instead['GET /preferences'];
  await fold(0);
  await fold(0);
  expect(new Set(kept.folded_priority_sections)).toEqual(new Set([IMPORTANT, STARRED, REST]));
  expect(sections()).toEqual([['Important and unread1', false], ['Everything else1', false]]);

  // What can't be saved stays as it is here, and goes along with the next one.
  instead['PUT /preferences'] = 503;
  await fold(0);
  expect(sections()).toEqual([['Important and unread1', true], ['Everything else1', false]]);
  delete instead['PUT /preferences'];
  await fold(1);
  expect(kept.folded_priority_sections).toEqual([STARRED]);
});

it('saves what was folded last when it changes faster than it is saved', async () => {
  const [one] = fixture('deliveries').deliveries;
  instead[`GET ${BOX}/deliveries`] = (q: URLSearchParams) => (q.has('starred_only') || q.has('important_only') ? {} : { deliveries: [{ ...one, is_read: true, is_starred: false }] });
  await open(`${BOX}/inbox`, '.up-section');
  const answers: (() => void)[] = [];
  const fetched = fetch;
  vi.stubGlobal('fetch', async (url: string, init: RequestInit) => {
    if (init.method === 'PUT') await new Promise<void>((done) => answers.push(done));
    return fetched(url, init);
  });
  for (let i = 0; i < 3; i++) {
    el.querySelector<HTMLElement>('.up-section > void-collapsible-trigger')!.click();
    await settle();
  }
  await open(`${BOX}/archive`, '.up-mail'); // also when it was left
  expect(answers).toHaveLength(1);
  answers[0]!();
  await settle();
  expect(kept.folded_priority_sections).toEqual(['PRIORITY_INBOX_SECTION_REST']);
  for (const done of answers) done();
});

it('keeps the open message among the important ones until another is opened', async () => {
  const [one] = fixture('deliveries').deliveries;
  const mail = (id: string) => ({ ...one, id, subject: id, is_read: false, is_starred: false, is_important: true });
  let all = ['a', 'b', 'c'].map(mail);
  instead[`GET ${BOX}/deliveries`] = (q: URLSearchParams) => ({ deliveries: all.filter((d) => !q.has('starred_only') && (!q.has('unread_only') || !d.is_read)) });
  for (const { id } of all) instead[`GET ${BOX}/deliveries/${id}`] = { ...fixture('delivery'), id, is_read: false, is_important: true };
  instead[`PATCH ${BOX}/deliveries/b`] = fixture('delivery');
  const shown = () => [...el.querySelectorAll('.up-section')].map((s) => texts([...s.querySelectorAll('.up-what')]).join(' '));
  const select = async (id: string) => {
    [...el.querySelectorAll<HTMLElement>('.up-what')].find((a) => a.textContent === id)!.click();
    await vi.waitFor(() => expect(trigger('More actions')).toBeDefined());
    await settle();
  };
  await open(`${BOX}/inbox`, '.up-section');
  await select('b');
  all = all.map((d) => (d.id === 'b' ? { ...d, is_read: true } : d));
  await click('More actions', 'Mark read');
  expect(shown()).toEqual(['a b c']);
  await select('c');
  expect(shown()).toEqual(['a c', 'b']);
  // One that was opened from elsewhere stays there.
  await select('b');
  expect(shown()).toEqual(['a c', 'b']);

  // Said not to be important, it goes at once.
  await select('c');
  instead[`PATCH ${BOX}/deliveries/c`] = fixture('delivery');
  all = all.map((d) => (d.id === 'c' ? { ...d, is_read: true, is_important: false } : d));
  await click('More actions', 'Mark not important');
  expect(shown()).toEqual(['a', 'b c']);
});

it('shows how each message starts in its row', async () => {
  await open(`${BOX}/inbox`, '.up-section');
  const starts = () => [...el.querySelectorAll('.up-mail')].map((r) => r.querySelector('.up-preview')?.textContent);
  expect(starts()).toEqual(fixture('deliveries').deliveries.map((d: any) => d.snippet));
  // An older server gives none, and a message may have no text.
  const [a, b] = fixture('deliveries').deliveries;
  instead[`GET ${BOX}/deliveries`] = { deliveries: [{ ...a, snippet: undefined }, { ...b, snippet: '' }] };
  await open(`${BOX}/archive`, '.up-mail');
  expect(starts()).toEqual([undefined, undefined]);
});

it('priority inbox shows more of the rest when asked to, and reads on for it', async () => {
  const [, plain] = fixture('deliveries').deliveries;
  const many = Array.from({ length: 620 }, (_, i) => ({ ...plain, id: `dlv_${i}` }));
  instead[`GET ${BOX}/deliveries`] = (q: URLSearchParams) => {
    if ([...q.keys()].some((k) => k.endsWith('_only'))) return {};
    const from = Number(q.get('page_token') ?? 0);
    const to = from + Number(q.get('page_size'));
    return { deliveries: many.slice(from, to), next_page_token: to < many.length ? String(to) : '' };
  };
  await open(`${BOX}/inbox`, '.up-section');
  const count = () => el.querySelector('.up-section .up-count')!.textContent;
  const more = () => [...el.querySelectorAll<HTMLElement>('.up-section void-button')].find((b) => name(b) === 'Show more');
  expect([count(), el.querySelectorAll('.up-mail').length]).toEqual(['500+', 50]);
  // Waits for the rows alone: to compare all of so long a page is slow.
  for (let rows = 100; rows <= 500; rows += 50) {
    more()!.click();
    await vi.waitFor(() => expect(el.querySelectorAll('.up-mail')).toHaveLength(rows), { timeout: 5_000 });
  }
  await vi.waitFor(() => expect(count()).toBe('620'), { timeout: 5_000 });
  expect(el.querySelectorAll('.up-mail')).toHaveLength(500);
}, 30_000);

/** Commands of the browser that jsdom doesn't have, on all of the text. */
function commands() {
  const done: string[] = [];
  const wrap = (tag: string, href?: string) => {
    const area = el.querySelector('.up-editor')!;
    for (const line of area.children) {
      const inside = document.createElement(tag);
      if (href) inside.setAttribute('href', href);
      inside.append(...line.childNodes);
      line.append(inside);
    }
  };
  const tags: Record<string, string> = { bold: 'b', italic: 'i', underline: 'u' };
  Object.assign(document, {
    execCommand: (name: string, _: boolean, value?: string) => {
      done.push(value ? `${name} ${value}` : name);
      if (tags[name]) wrap(tags[name]);
      if (name === 'createLink') wrap('a', value);
      return true;
    },
    queryCommandState: () => false,
  });
  return done;
}

it('composer rich text formatting bar stays at most four controls and sends bodyHtml', async () => {
  const done = commands();
  const write = (text: string) => {
    const area = el.querySelector('.up-editor')!;
    area.replaceChildren(...text.split('\n').map((line) => Object.assign(document.createElement('div'), { textContent: line })));
    area.dispatchEvent(new Event('input', { bubbles: true }));
  };
  const toolbar = () => el.querySelector('void-toolbar')!;
  const press = (label: string) => [...toolbar().querySelectorAll<HTMLElement>('void-toggle, void-button')].find((b) => name(b) === label)!.click();
  const save = async () => {
    const sent = () => calls.filter((c) => c.method === 'POST');
    const before = sent().length;
    [...el.querySelectorAll<HTMLElement>('.up-foot void-button')].find((b) => name(b) === 'Save draft')!.click();
    await vi.waitFor(() => expect(sent()).toHaveLength(before + 1));
    await settle();
    return sent().at(-1)!.body;
  };
  instead[`POST ${BOX}/drafts`] = fixture('draft-editing');
  const drawer = () => open(`${BOX}/drafts/new`, '.up-composer .up-editor', false);
  const reply = async () => {
    await open(`${BOX}/inbox/dlv_order`, 'h2', false);
    [...el.querySelectorAll<HTMLElement>('.up-sheet header void-button')].find((b) => name(b) === 'Reply')!.click();
    await vi.waitFor(() => expect(el.querySelector('.up-reply .up-editor')).not.toBeNull());
    await settle();
  };
  try {
    for (const width of [1440, 390]) {
      vi.stubGlobal('innerWidth', width);
      for (const show of [drawer, reply]) {
        await show();
        narrow();
        expect(names(controls(toolbar()))).toEqual(['Bold', 'Italic', 'Insert link', 'Formatting']);
        expect(labels('Formatting')).toEqual(['Underline', 'Bulleted list', 'Numbered list', 'Clear formatting']);

        write('Hello Ann\n<b>not markup</b>');
        press('Bold');
        await vi.waitFor(() => expect(el.querySelectorAll('.up-editor b')).toHaveLength(2));
        expect(await save()).toMatchObject({
          body_text: 'Hello Ann\n<b>not markup</b>',
          body_html: '<div><b>Hello Ann</b></div><div><b>&lt;b&gt;not markup&lt;/b&gt;</b></div>',
        });
      }
    }
    await reply();
    write('One');
    done.length = 0;
    for (const [item, last] of [
      ['Bulleted list', 'insertUnorderedList'],
      ['Numbered list', 'insertOrderedList'],
      ['Clear formatting', 'unlink'],
      ['Underline', 'underline'],
    ] as const) {
      await click('Formatting', item);
      await vi.waitFor(() => expect(done.at(-1)).toBe(last));
    }
    expect(done.filter((c) => !/^(styleWithCSS|defaultParagraphSeparator) /.test(c))).toEqual(['insertUnorderedList', 'insertOrderedList', 'removeFormat', 'unlink', 'underline']);
    expect(await save()).toMatchObject({ body_text: 'One', body_html: '<div><u>One</u></div>' });

    // A link goes only where a message may link to.
    await reply();
    write('our plans');
    const area = el.querySelector('.up-editor')!;
    document.getSelection()!.selectAllChildren(area);
    document.dispatchEvent(new Event('selectionchange'));
    press('Insert link');
    const dialog = () => el.querySelector('.up-text void-dialog');
    await vi.waitFor(() => expect(dialog()).not.toBeNull());
    const address = async (value: string) => {
      dialog()!.querySelector('void-field[label="Link address"] void-input')!.dispatchEvent(new CustomEvent('void-input', { detail: { value } }));
      await settle();
    };
    const submit = async () => {
      dialog()!.querySelector('form')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }));
      await settle();
    };
    for (const bad of ['', 'javascript:alert(1)', 'data:text/html,x', 'plans']) {
      await address(bad);
      await submit();
      expect(dialog(), bad).not.toBeNull();
    }
    await address('https://example.org/plans');
    await submit();
    await vi.waitFor(() => expect([dialog(), area.querySelector('a')?.getAttribute('href')]).toEqual([null, 'https://example.org/plans']));
    expect(await save()).toMatchObject({ body_text: 'our plans (https://example.org/plans)', body_html: '<div><a href="https://example.org/plans">our plans</a></div>' });

    // Plain text stays that, line for line.
    await drawer();
    write('One\n\n  two');
    const plain = await save();
    expect(plain.body_text).toBe('One\n\n  two');
    expect(plain).not.toHaveProperty('body_html');
  } finally {
    Reflect.deleteProperty(document, 'execCommand');
    Reflect.deleteProperty(document, 'queryCommandState');
  }
}, 20_000); // both editors at both sizes, one after the other

describe('draft editor overflow menu actions remain reachable', () => {
  const show = (more: object = {}) => {
    instead[`GET ${DRAFT}`] = { ...fixture('draft-editing'), ...more };
    instead[`POST ${DRAFT}/request-review`] = { ...fixture('draft-editing'), revision: '3', status: 'DRAFT_STATUS_PENDING_REVIEW' };
    instead[`DELETE ${DRAFT}`] = 204;
    return open(`${BOX}/drafts/drf_mine`, '.up-editor');
  };

  it.each([
    ['a click', click],
    ['keys', type],
  ])('with %s, when a person wrote it', async (_, choose) => {
    await show();
    expect(primary()).toEqual(['Send message', 'Save draft', 'More actions']);
    expect(labels('More actions')).toEqual(['Add file', 'Request review', 'Delete draft']);
    expect((items('More actions').at(-1) as any).destructive).toBe(true);
    const picker = vi.spyOn(el.querySelector<HTMLInputElement>('input[type="file"]')!, 'click').mockImplementation(() => {});
    await choose('More actions', 'Add file');
    expect(picker).toHaveBeenCalledOnce();
    await choose('More actions', 'Delete draft');
    expect(calls.filter((c) => c.method === 'DELETE')).toHaveLength(0); // it asks first
    el.querySelector('void-dialog form')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }));
    await settle();
    expect(calls.filter((c) => c.method === 'DELETE')).toHaveLength(1);
    await show();
    await choose('More actions', 'Request review');
    expect(calls.filter((c) => c.path.endsWith('/request-review'))).toHaveLength(1);
    expect(place()).toBe(`/uplink${BOX}/review`);
  });

  it('when an agent wrote it', async () => {
    await show({ author: { kind: 'agent', id: 'agt_helper' } });
    expect(primary()).toEqual(['Request review', 'Save draft', 'More actions']);
    expect(labels('More actions')).toEqual(['Add file', 'Delete draft']);
    await click('More actions', 'Delete draft');
    expect(el.querySelector('void-dialog-title')!.textContent).toBe('Delete draft');
  });

  it('when it is not saved yet', async () => {
    await open(`${BOX}/drafts/new`, '.up-editor');
    expect(labels('More actions')).toEqual(['Add file', 'Request review']);
  });
});

describe('every view is reachable from the sidebar, and every settings tab', () => {
  const link = (label: string) => [...el.querySelectorAll<HTMLElement>('nav a')].find((a) => a.querySelector('.up-label')!.textContent === label);
  const views = () => texts([...el.querySelectorAll(':is(.up-folders, .up-utilities) .up-label')]);

  it.each([
    ['a click', click],
    ['keys', type],
  ])('with %s', async (_, choose) => {
    await open(`${BOX}/inbox`, '.up-mail');
    expect(views()).toEqual(['Inbox', 'Sent', 'Drafts', 'Review', 'Archive', 'Trash', 'Quarantine', 'Settings']);
    for (const [label, path] of [
      ['Sent', `${BOX}/sent`],
      ['Drafts', `${BOX}/drafts`],
      ['Review', `${BOX}/review`],
      ['Archive', `${BOX}/archive`],
      ['Trash', `${BOX}/trash`],
      ['Quarantine', '/quarantine'],
      ['Settings', '/settings'],
    ] as const) {
      link(label)!.click();
      await settle();
      expect(place()).toBe(`/uplink${path}`);
      expect([...el.querySelectorAll('nav a[aria-current="page"]')]).toEqual([link(label)]);
      expect(el.querySelector('h1')!.textContent).toBe(label);
    }
    expect(labels('More settings')).toEqual(['Senders', 'Mailboxes', 'Suppressions', 'Agent sending']);
    for (const [label, tab, add] of [
      ['Senders', 'senders', 'Add sender'],
      ['Mailboxes', 'mailboxes', 'Add mailbox'],
      ['Suppressions', 'suppressions', 'Add suppression'],
      ['Agent sending', 'sending', 'Allow agent sending'],
    ] as const) {
      await choose('More settings', label);
      expect(place()).toBe(`/uplink/settings?tab=${tab}`);
      expect(name(trigger('More settings')!)).toBe(`More settings: ${label}`);
      expect(texts([...el.querySelectorAll(`section[aria-label="${label}"] void-button`)])).toContain(add);
      expect(el.querySelector('void-tabs-trigger[aria-selected="true"]')).toBeNull();
    }
    el.querySelector<HTMLElement>('void-tabs-trigger[value="domains"]')!.click();
    await settle();
    expect(place()).toBe('/uplink/settings?tab=domains');
    expect(el.querySelector('void-tabs-trigger[aria-selected="true"]')!.textContent).toBe('Domains');
    expect(texts([...el.querySelectorAll('void-tabs-content void-button')])).toContain('Add domain');
    expect(name(trigger('More settings')!)).toBe('More settings');
  }, 20_000); // it opens every view, one after the other

  it('only for those who may use them', async () => {
    instead = { 'GET /providers': 403, 'GET /quarantine': 403, 'GET /mailboxes/mbx_helper/send-authorizations': 403 };
    await open(`${BOX}/inbox`, '.up-mail');
    expect(views()).toEqual(['Inbox', 'Sent', 'Drafts', 'Review', 'Archive', 'Trash']);
    delete instead['GET /mailboxes/mbx_helper/send-authorizations'];
    await open('/settings?tab=providers', 'void-tabs-trigger');
    expect(views()).toEqual(['Inbox', 'Sent', 'Drafts', 'Review', 'Archive', 'Trash', 'Settings']);
    expect(texts([...el.querySelectorAll('void-tabs-trigger')])).toEqual(['Agent sending']);
    expect(trigger('More settings')).toBeUndefined();
  });
});

it('shows every status of sent mail by default, and says what is unread or starred', async () => {
  await open(`${BOX}/sent`, '.up-mail');
  const all = [...el.querySelectorAll('option')].find((o) => o.value === '0')!;
  expect([all.textContent, all.selected]).toEqual(['All statuses', true]);
  await open(`${BOX}/inbox`, '.up-mail');
  const [unread, seen] = el.querySelectorAll('.up-mail');
  const marks = (row: Element) => [...row.querySelectorAll('[role="img"]')].map(name);
  expect(marks(unread!)).toEqual(['Unread', 'Attachments 1', 'Starred']);
  expect(marks(seen!)).toEqual([]);
});

describe('the mailboxes in the sidebar', () => {
  const NAMES = ['Personal', 'Support', 'Vendors', 'Billing', 'Careers', 'Press'];
  /** So many mailboxes, in the pages that are asked for. */
  const many = (total: number) => {
    const all = Array.from({ length: total }, (_, i) => ({
      id: i === 1 ? 'mbx_support' : `mbx_${i}`,
      name: NAMES[i] ?? `Team ${i}`,
      addresses: [`box${i}@example.com`],
      mailbox_class: 'MAILBOX_CLASS_HUMAN',
      unread_count: String(i < 4 ? i + 1 : 0),
    }));
    instead['GET /mailboxes'] = (q: URLSearchParams) => {
      const from = Number(q.get('page_token') ?? 0);
      const to = from + Number(q.get('page_size'));
      return { mailboxes: all.slice(from, to), ...(to < total ? { next_page_token: String(to) } : {}) };
    };
    for (const m of all) instead[`GET /mailboxes/${m.id}`] = m;
  };
  const others = () => el.querySelector<HTMLElement & { open: boolean }>('.up-others');
  const opener = () => others()!.querySelector<HTMLElement>('.up-others-row')!;
  const inline = () => texts([...el.querySelectorAll('.up-mailboxes .up-label')]);
  const listed = () => [...el.querySelectorAll<HTMLElement>('.up-found a')];
  const more = () => [...el.querySelectorAll<HTMLElement>('.up-found void-button')].find((b) => name(b) === 'Show more');
  const asked = () => calls.filter((c) => c.path.startsWith('/mailboxes?')).length;
  const phone = () => window.innerWidth < 768;
  /** What the others are listed in: beside their row, or a sheet of its own. */
  const panel = () => el.querySelector<HTMLElement>(phone() ? 'void-drawer.up-panel' : '.up-others void-popover-content');
  const isOpen = () => (phone() ? panel() !== null : others()!.open);
  const show = async () => {
    opener().click();
    await vi.waitFor(() => expect(isOpen()).toBe(true));
    await settle();
  };
  /** Searches, and waits until these are what is listed. */
  const search = async (value: string, found: string[]) => {
    panel()!.querySelector('void-input')!.dispatchEvent(new CustomEvent('void-input', { detail: { value } }));
    await vi.waitFor(() => expect(texts(listed())).toEqual(found), { timeout: 4_000 });
  };
  /** The same on a computer and in the drawer of a phone. */
  const sizes = async (check: () => Promise<void>) => {
    await open(`${BOX}/inbox`, '.up-mail');
    await check();
    calls = [];
    vi.stubGlobal('innerWidth', 390);
    const drawer = async () => {
      el.querySelector<HTMLElement>('void-button[aria-label="Menu"]')!.click();
      await settle();
      expect(el.querySelector('void-drawer .up-mailboxes')).not.toBeNull();
    };
    await open(`${BOX}/inbox`, '.up-mail', false);
    await drawer();
    await check();
  };

  it('sidebar shows at most three mailboxes and opens others dropdown for more', async () => {
    many(101); // the fewest that take three pages
    await sizes(async () => {
      expect(inline()).toEqual(['Personal', 'Support', 'Vendors']);
      expect(names([opener()])).toEqual(['Others4+']); // unread ones, of those that are known
      expect(controls(opener().parentElement!)).toHaveLength(1);
      await show();
      // The drawer has no room beside it, so a sheet takes its place.
      expect(el.querySelectorAll('void-drawer')).toHaveLength(phone() ? 1 : 0);
      const field = panel()!.querySelector('void-input')!;
      expect([name(field), field.getAttribute('placeholder')]).toEqual(['Find a mailbox', 'Find a mailbox']);
      expect(texts(listed()).slice(0, 3)).toEqual(['Billing4', 'Careers', 'Press']); // each with what is unread
      expect([listed().length, asked()]).toEqual([47, 1]);
      more()!.click();
      await vi.waitFor(() => expect([listed().length, asked()]).toEqual([97, 2]), { timeout: 4_000 });
      expect(isOpen()).toBe(true);
      // One that no page had yet is found too.
      await search('BOX100@', ['Team 100']);
      expect(asked()).toBe(3);
      expect(more()).toBeUndefined();
      await search('nobody', []);
      expect(el.querySelector('.up-found')!.textContent).toContain('No mailboxes available.');
      await search('bill', ['Billing4']);
      listed()[0]!.click();
      await settle();
      expect(place()).toBe('/uplink/mailboxes/mbx_3/inbox');
      if (!el.querySelector('.up-mailboxes')) {
        el.querySelector<HTMLElement>('void-button[aria-label="Menu"]')!.click(); // choosing closed the drawer
        await settle();
      }
      expect(isOpen()).toBe(false);
      expect(inline()).toEqual(['Personal', 'Support', 'Billing']);
      expect(el.querySelector('.up-mailboxes a[aria-current]')!.textContent).toBe('Billing4');
      await show();
      expect(texts(listed())[0]).toBe('Vendors3'); // it made room, and isn't lost
    });
  }, 20_000); // both sizes, one after the other, with a hundred mailboxes

  it('sidebar unread counts use blue, review uses red, and others sums hidden mailboxes', async () => {
    many(6);
    const NUMBERS = ['3', '2', '5', '1200', '7', '1']; // the last three are hidden
    const all = instead['GET /mailboxes'] as (q: URLSearchParams) => { mailboxes: any[] };
    let next: object = {};
    instead['GET /mailboxes'] = (q: URLSearchParams) => ({ mailboxes: all(q).mailboxes.map((m, i) => ({ ...m, unread_count: NUMBERS[i] })), ...next });
    instead['GET /mailboxes/mbx_support'] = 404;
    const badge = (row: Element) => {
      const b = row.querySelector('void-badge')!;
      return [b.textContent, b.getAttribute('color')];
    };
    await sizes(async () => {
      expect([...el.querySelectorAll('.up-mailboxes > a')].map(badge)).toEqual([['3', 'info'], ['2', 'info'], ['5', 'info']]);
      expect(badge(opener())).toEqual(['1208', 'info']);
      // The name first, then how many, then the dots: nothing before it, and no arrow.
      expect([...opener().children].map((c) => c.className)).toEqual(['up-label', 'up-count', 'up-icon']);
      const folder = (label: string) => [...el.querySelectorAll('.up-folders > a')].find((a) => a.querySelector('.up-label')!.textContent === label)!;
      expect(badge(folder('Inbox'))).toEqual(['2', 'info']);
      expect(badge(folder('Review'))).toEqual(['1', 'error']);
    });
    next = { next_page_token: '6' }; // there are more that nobody has counted
    vi.stubGlobal('innerWidth', 1024);
    await open(`${BOX}/inbox`, '.up-mail');
    expect(badge(opener())).toEqual(['1208+', 'info']);
  }, 20_000);

  it('sidebar omits others dropdown when three or fewer mailboxes exist', async () => {
    for (const total of [2, 3]) {
      many(total);
      vi.stubGlobal('innerWidth', 1024);
      await sizes(async () => {
        expect(inline()).toEqual(NAMES.slice(0, total));
        expect(others()).toBeNull();
      });
    }
    many(4);
    vi.stubGlobal('innerWidth', 1024);
    await open(`${BOX}/inbox`, '.up-mail');
    expect(others()).not.toBeNull();
  }, 20_000); // two numbers of mailboxes at both sizes
});
