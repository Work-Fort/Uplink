// SPDX-License-Identifier: Apache-2.0
// The sidebar, the list, and the sheets over it, on a computer and on a phone.
import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import { mount, unmount } from '../src/index';

const files = import.meta.glob<any>('../public/**/*.json', { eager: true, import: 'default' });
const read = (file: string) => files[`../public/${file}`];
const declared = read('mfe-verify.json') as { fixtures: { path: string; status?: number; file: string }[] };
const fixture = (file: string) => structuredClone(read(`mfe-verify/fixtures/${file}.json`));
const BOX = '/uplink/mailboxes/mbx_support';

let el: HTMLElement;
let calls: { method: string; path: string; body: any }[];
let instead: Record<string, unknown>;

beforeEach(() => {
  el = document.body.appendChild(document.createElement('div'));
  calls = [];
  instead = {};
  vi.stubGlobal('fetch', async (url: string, init: RequestInit) => {
    const [path] = url.split('?');
    calls.push({ method: init.method!, path: path!, body: typeof init.body === 'string' ? JSON.parse(init.body) : undefined });
    const said = instead[`${init.method} ${path}`];
    if (said) return new Response(JSON.stringify(said));
    const known = declared.fixtures.find((f) => f.path === url) ?? declared.fixtures.find((f) => f.path === path);
    if (init.method !== 'GET' || !known) return new Response(JSON.stringify({ status: 404, code: 'not_found' }), { status: 404 });
    return new Response(JSON.stringify(read(`mfe-verify/fixtures/${known.file}`)), { status: known.status ?? 200 });
  });
});
afterEach(() => {
  unmount(el);
  el.remove();
  vi.unstubAllGlobals();
  window.history.replaceState(null, '', '/');
});

const settle = () => new Promise((done) => setTimeout(done, 30));
async function open(route: string) {
  window.history.replaceState(null, '', route);
  mount(el, { apiBase: '', connected: true, route });
  await vi.waitFor(() => expect(el.querySelector('.up-mail')).not.toBeNull());
  await settle();
}
const $ = (selector: string) => el.querySelector<HTMLElement>(selector);
const name = (e: Element) => e.getAttribute('aria-label') ?? e.textContent!.trim();
const buttons = (label: string, within: Element = el) => [...within.querySelectorAll('void-button')].filter((b) => name(b) === label);
async function press(label: string, within?: Element) {
  const [button] = buttons(label, within);
  expect(button, label).toBeDefined();
  button!.dispatchEvent(new CustomEvent('void-click'));
  await settle();
}
const at = () => window.location.pathname;
const title = () => $('.up-pane h1')!.textContent;
const value = (label: string) => ($(`void-field[label="${label}"] :is(void-input, void-textarea)`) as any).value as string;

it('renders 2-pane sidebar and opens message in reading sheet', async () => {
  await open(`${BOX}/inbox`);
  expect([...el.querySelectorAll('void-sidebar .up-mailboxes .up-label')].map(name)).toEqual(['Support', 'Agent: Helper']);
  expect([...el.querySelectorAll('void-sidebar :is(.up-folders, .up-utilities) .up-label')].map(name)).toEqual(['Inbox', 'Sent', 'Drafts', 'Review', 'Archive', 'Trash', 'Quarantine', 'Settings']);
  expect($('.up-sheet')).toBeNull();
  const list = $('.up-pane void-list')!;
  $('.up-mail a')!.click();
  await settle();
  expect(at()).toBe(`${BOX}/inbox/dlv_order`);
  expect($('.up-reading h2')!.textContent).toBe('Question about my order');
  expect($('.up-pane void-list')).toBe(list); // the same list, still where it was
  expect([...el.querySelectorAll('.up-mail')].map((r) => (r as any).selected)).toEqual([true, false]);
  await press('Close');
  expect(at()).toBe(`${BOX}/inbox`);
  expect($('.up-sheet')).toBeNull();
  expect($('.up-pane void-list')).toBe(list);
});

it('says in the list at once what was changed in the sheet', async () => {
  await open(`${BOX}/inbox/dlv_order`);
  const list = fixture('deliveries');
  instead = { 'PATCH /v1/mailboxes/mbx_support/deliveries/dlv_order': fixture('delivery'), 'GET /v1/mailboxes/mbx_support/deliveries': { deliveries: [list.deliveries[1]] } };
  await press('Archive');
  expect(at()).toBe(`${BOX}/inbox`);
  expect([...el.querySelectorAll('.up-what')].map(name)).toEqual(['Thank you']);
});

it('opens inline reply composer beneath message inside reading sheet', async () => {
  await open(`${BOX}/inbox/dlv_order`);
  await press('Reply');
  const reply = $('.up-reading .up-reply')!;
  expect($('.up-reading void-prose')!.compareDocumentPosition(reply) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  expect(at()).toBe(`${BOX}/inbox/dlv_order`);
  expect($('.up-composer')).toBeNull();
  expect(($('.up-reply select') as HTMLSelectElement).value).toBe('snd_support');
  expect([value('To'), value('Subject')]).toEqual(['Ann Example <ann@example.org>', 'Re: Question about my order']);
  expect(buttons('Send message', reply)).toHaveLength(1);
  instead = { 'POST /v1/mailboxes/mbx_support/drafts': fixture('draft-editing') };
  await press('Save draft', reply);
  expect(calls.find((c) => c.method === 'POST')!.body).toMatchObject({ in_reply_to_delivery_id: 'dlv_order', subject: 'Re: Question about my order' });
  expect(at()).toBe(`${BOX}/inbox/dlv_order`); // the message stays open
  expect($('.up-reply')).toBe(reply);
});

it('opens new compose in right drawer while preserving inbox feed', async () => {
  await open(`${BOX}/inbox`);
  const list = $('.up-pane void-list')!;
  await press('Compose');
  expect(at()).toBe(`${BOX}/drafts/new`);
  expect($('.up-composer h2')!.textContent).toBe('Compose');
  expect($('.up-composer void-textarea')).not.toBeNull();
  expect([title(), $('.up-pane void-list')]).toEqual(['Inbox', list]);
  expect($('.up-pane')!.hasAttribute('inert')).toBe(false);
  await press('Close');
  expect(at()).toBe(`${BOX}/inbox`);
  expect($('.up-composer')).toBeNull();
  expect($('.up-pane void-list')).toBe(list);
});

it('phone menu button opens navigation drawer and reader shows back button', async () => {
  vi.stubGlobal('innerWidth', 390);
  await open(`${BOX}/inbox`);
  expect($('void-sidebar')).toBeNull();
  expect(title()).toBe('Inbox');
  expect(buttons('Compose')).toHaveLength(1);
  await press('Menu');
  const drawer = $('void-drawer')!;
  expect([...drawer.querySelectorAll('.up-label')].map(name)).toEqual(['Support', 'Agent: Helper', 'Inbox', 'Sent', 'Drafts', 'Review', 'Archive', 'Trash', 'Quarantine', 'Settings']);
  [...drawer.querySelectorAll<HTMLElement>('.up-folders a')][4]!.click();
  await settle();
  expect([title(), $('void-drawer')]).toEqual(['Archive', null]);
  $('.up-mail a')!.click();
  await settle();
  expect(buttons('Back')).toHaveLength(1);
  expect(buttons('Close')).toHaveLength(0);
  expect($('.up-pane')!.hasAttribute('inert')).toBe(true);
  await press('Back');
  expect(at()).toBe(`${BOX}/archive`);
  expect($('.up-sheet')).toBeNull();
  await press('Compose');
  expect(buttons('Back')).toHaveLength(1);
});
