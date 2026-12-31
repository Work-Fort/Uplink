// SPDX-License-Identifier: Apache-2.0
// The Void components aren't loaded here: their events are sent by hand. The
// answers are the fixtures of the verifier, unless a test says otherwise.
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { manifest, mount, unmount } from '../src/index';

const files = import.meta.glob<any>('../public/**/*.json', { eager: true, import: 'default' });
const read = (file: string) => files[`../public/${file}`];
const declared = read('mfe-verify.json') as { fixtures: { path: string; status?: number; file: string }[] };
const fixture = (file: string) => structuredClone(read(`mfe-verify/fixtures/${file}.json`));

const later = globalThis.setTimeout; // the real one, also while a test has a fake clock
const BOX = '/mailboxes/mbx_support';
const API = '/forts/home/api/uplink/v1';

interface Call {
  method: string;
  path: string;
  body: any;
  init: RequestInit;
}

/** Enough of a WebSocket to be opened, spoken on and closed by a test. */
class Socket {
  static all: Socket[] = [];
  onopen: (() => void) | null = null;
  onmessage: ((m: { data: string }) => void) | null = null;
  onclose: (() => void) | null = null;
  closed = false;
  constructor(readonly url: URL) {
    Socket.all.push(this);
  }
  close() {
    this.closed = true;
    this.onclose?.();
  }
}

let el: HTMLElement;
let calls: Call[];
let opened: string[];
/** What a test answers instead of a fixture: a body, or a status with one. */
let instead: (call: Call) => unknown;

const settle = (ms = 400) => vi.advanceTimersByTimeAsync(ms);
const text = () => el.textContent!.replace(/\s+/g, ' ');
const sent = (method: string, path: string | RegExp) =>
  calls.filter((c) => c.method === method && (typeof path === 'string' ? c.path.split('?')[0] === path : path.test(c.path)));
const send = (on: Element, type: string, detail?: unknown) => {
  on.dispatchEvent(new CustomEvent(type, { detail, bubbles: true, cancelable: true }));
  return settle();
};
const buttons = (name: string, within: Element = el) => [...within.querySelectorAll('void-button')].filter((b) => b.textContent!.trim() === name);
const press = (name: string, within?: Element) => {
  const [found] = buttons(name, within);
  if (!found) throw new Error(`no button ${name} in ${text()}`);
  return send(found, 'void-click');
};
/** Chooses an item of an overflow menu. */
const choose = (name: string) => {
  const found = [...el.querySelectorAll('void-dropdown-menu-item')].find((i) => i.textContent!.trim() === name);
  if (!found) throw new Error(`no menu item ${name} in ${text()}`);
  return send(found, 'void-select', { value: found.getAttribute('value') });
};
/** What is in a row and in the menu next to it. */
const inRow = (links: string, menu: string) =>
  [...el.querySelectorAll(`${links}, void-dropdown-menu:has([aria-label^="${menu}"]) void-dropdown-menu-item`)].map((e) => e.textContent);
const disabled = (name: string) => (buttons(name)[0] as any).disabled as boolean;
const dialog = () => el.querySelector('void-dialog')!;
const submit = () => send(dialog().querySelector('form')!, 'submit');
const field = (label: string) => el.querySelector(`void-field[label="${label}"]`)!.querySelector('void-input, void-textarea, select')!;
const type = (label: string, value: string) => send(field(label), 'void-input', { value });
/** Writes the message, a block for each line as a browser does. */
const write = (value: string) => {
  const area = el.querySelector('.up-editor')!;
  area.replaceChildren(...value.split('\n').map((line) => Object.assign(document.createElement('div'), { textContent: line })));
  return send(area, 'input');
};
const problem = (status: number, code: string, detail = code) => [status, { status, code, detail }];
const event = (kind: string, resource: string, revision = '9', id = `evt_${kind}_${revision}`) => ({
  event_id: id,
  mailbox_id: 'mbx_support',
  kind: `MAILBOX_EVENT_KIND_${kind}`,
  resource_id: resource,
  revision,
});

async function open(route = '') {
  mount(el, { fort: 'home', apiBase: '/forts/home/api/uplink', connected: true, route: `/forts/home/uplink${route}` });
  await settle();
}
/** Answers the routes named here, and lets the event stream open. */
const answer = (routes: Record<string, unknown>) => {
  const before = instead;
  instead = (call) => {
    const key = `${call.method} ${call.path.split('?')[0]}`;
    if (key in routes) return typeof routes[key] === 'function' ? (routes[key] as (c: Call) => unknown)(call) : routes[key];
    return before(call);
  };
};
const online = () => answer({ 'GET /events': { events: [], next_cursor: 'cur_0' } });

beforeEach(() => {
  vi.useFakeTimers({ now: Date.parse('2026-12-21T12:00:00Z') });
  el = document.body.appendChild(document.createElement('div'));
  calls = [];
  opened = [];
  Socket.all = [];
  instead = () => undefined;
  vi.stubGlobal('WebSocket', Socket);
  vi.stubGlobal('open', (url: string, target: string, features: string) => {
    expect([target, features]).toEqual(['_blank', 'noopener,noreferrer']);
    opened.push(url);
    return null;
  });
  vi.stubGlobal('fetch', async (url: string, init: RequestInit) => {
    const own = url.startsWith(`${API}/`);
    if (own) expect(Object.keys(init.headers!)).not.toContain('Authorization');
    const path = own ? url.slice(API.length) : url;
    const call = { method: init.method!, path, body: typeof init.body === 'string' ? JSON.parse(init.body) : init.body, init };
    calls.push(call);
    const said = await instead(call);
    if (said instanceof Error) throw said;
    const known = declared.fixtures.find((f) => f.path === `/v1${path}`) ?? declared.fixtures.find((f) => f.path === `/v1${path.split('?')[0]}`);
    const got =
      said ?? (call.method === 'GET' && known ? [known.status ?? 200, read(`mfe-verify/fixtures/${known.file}`)] : problem(404, 'not_found'));
    const [status, body] = Array.isArray(got) ? got : [200, got];
    return new Response(status === 204 ? null : JSON.stringify(body), { status });
  });
});

afterEach(() => {
  unmount(el);
  el.remove();
  vi.unstubAllGlobals();
  vi.useRealTimers();
  window.history.replaceState(null, '', '/');
});

describe('the module', () => {
  it('says the same as /ui/health', () => {
    expect(manifest).toEqual({ name: 'uplink', label: 'Uplink', route: '/uplink', display: 'nav', icon: 'mail' });
  });

  it('leaves nothing behind', async () => {
    online();
    await open();
    expect(Socket.all).toHaveLength(1);
    unmount(el);
    const before = calls.length;
    await settle(120_000);
    expect(calls.length).toBe(before);
    expect(Socket.all).toHaveLength(1);
    expect(Socket.all[0]!.closed).toBe(true);
    expect(el.childElementCount).toBe(0);
  });

  it('keeps the address, and follows it', async () => {
    await open();
    el.querySelector<HTMLElement>('.up-mail a')!.click();
    await settle();
    expect(window.location.pathname).toBe('/forts/home/uplink/mailboxes/mbx_support/inbox/dlv_order');
    expect(el.querySelector('h2')!.textContent).toBe('Question about my order');
    window.history.pushState(null, '', '/forts/home/uplink/quarantine');
    window.dispatchEvent(new PopStateEvent('popstate'));
    await settle();
    expect(text()).toContain('Unverified routing');
    window.dispatchEvent(new CustomEvent('workfort:deep-link', { detail: { serviceRoute: '/uplink', path: '/uplink/settings?tab=domains' } }));
    await settle();
    expect(text()).toContain('example.com');
  });
});

describe('a folder', () => {
  it('is searched and paged by the service', async () => {
    const list = fixture('deliveries');
    answer({ [`GET ${BOX}/deliveries`]: (c: Call) => (c.path.includes('page_token') ? { deliveries: [list.deliveries[1]] } : { ...list, next_page_token: 'p2' }) });
    await open();
    await send(el.querySelector('void-segmented-control')!, 'void-change', { value: 'all' });
    expect(calls.filter((c) => c.path.includes('/deliveries')).at(-1)!.path).toBe(`${BOX}/deliveries?folder=DELIVERY_FOLDER_INBOX&page_size=25`);
    expect(el.querySelectorAll('.up-mail')).toHaveLength(2);
    await send(el.querySelector('void-pagination')!, 'void-change', { value: 2 });
    expect(calls.at(-1)!.path).toContain('page_token=p2');
    expect(el.querySelectorAll('.up-mail')).toHaveLength(1);
    answer({ [`GET ${BOX}/deliveries`]: {} });
    await send(el.querySelector('void-input[type="search"]')!, 'void-input', { value: 'invoice' });
    expect(calls.at(-1)!.path).toContain('q=invoice');
    expect(calls.at(-1)!.path).not.toContain('page_token');
    expect(text()).toContain('No matching messages.');
  });

  it('asks for mailboxes a page at a time', async () => {
    const page = (from: number) => Array.from({ length: 50 }, (_, i) => ({ id: `mbx_${from + i}`, name: `Box ${from + i}`, unread_count: '4', mailbox_class: 'MAILBOX_CLASS_HUMAN' }));
    answer({ 'GET /mailboxes': (c: Call) => (c.path.includes('page_token=more') ? { mailboxes: page(50) } : { mailboxes: page(0), next_page_token: 'more' }) });
    await open(`${BOX}/inbox`);
    const boxes = (of: string) => [...el.querySelectorAll(`${of} a`)];
    expect(sent('GET', '/mailboxes')).toHaveLength(1);
    expect(boxes('.up-mailboxes').map((b) => b.textContent)).toEqual(['Box 04', 'Box 14', 'Support2']); // the one that is open has a place
    expect(el.querySelector('.up-mailboxes a[aria-current]')!.textContent).toContain('Support');
    await send(el.querySelector('.up-others')!, 'void-open');
    expect(boxes('.up-found')).toHaveLength(48);
    expect(sent('GET', '/mailboxes')).toHaveLength(1); // no more than are needed
    await press('Show more');
    expect(sent('GET', '/mailboxes').map((c) => c.path)).toEqual(['/mailboxes?page_size=50', '/mailboxes?page_size=50&page_token=more']);
    expect(boxes('.up-found')).toHaveLength(98);
    expect(buttons('Show more')).toHaveLength(0);
  });

  it('shows only what is unread or starred when asked to', async () => {
    const list = fixture('deliveries');
    const [star, plain] = list.deliveries;
    await open(`${BOX}/inbox`);
    expect([...el.querySelector('void-segmented-control')!.children].map((c) => c.textContent)).toEqual(['Priority', 'Unread', 'All']);
    await send(el.querySelector('void-segmented-control')!, 'void-change', { value: 'unread' });
    expect(calls.at(-1)!.path).toContain('unread_only=true');
    unmount(el);
    // The service picks them, in one question.
    answer({ [`GET ${BOX}/deliveries`]: (c: Call) => (c.path.includes('starred_only=true') ? { deliveries: [star] } : { deliveries: [plain], next_page_token: 'p2' }) });
    await open(`${BOX}/archive`);
    const filters = el.querySelector('void-segmented-control')!;
    expect([...filters.children].map((c) => c.textContent)).toEqual(['All', 'Unread', 'Starred']);
    await send(filters, 'void-change', { value: 'unread' });
    expect(calls.at(-1)!.path).toContain('unread_only=true');
    const before = calls.length;
    await send(filters, 'void-change', { value: 'starred' });
    expect(calls.slice(before).filter((c) => c.path.includes('/deliveries'))).toHaveLength(1);
    expect(calls.at(-1)!.path).toContain('starred_only=true');
    expect([...el.querySelectorAll('.up-what')].map((s) => s.textContent)).toEqual(['Question about my order']);
  });

  it('says when there is nothing', async () => {
    answer({ 'GET /mailboxes': {} });
    await open();
    expect(text()).toContain('No mailboxes available.');
    expect(sent('GET', /deliveries/)).toHaveLength(0);
  });

  it('shows what became of sent mail', async () => {
    await open(`${BOX}/sent`);
    expect(text()).toContain('Partially delivered');
    await status('10');
    expect(calls.some((c) => c.path.includes('/submissions?state=SUBMISSION_STATE_FAILED_PERMANENT'))).toBe(true);
  });
});

/** Chooses what sent mail is listed. */
const status = (value: string) => {
  const select = el.querySelector<HTMLSelectElement>('.up-filter select')!;
  select.value = value;
  select.dispatchEvent(new Event('change', { bubbles: true }));
  return settle();
};
const subjects = () => [...el.querySelectorAll('.up-what')].map((s) => s.textContent);

it('sent view renders one unified list with inline status filter and omits unread', async () => {
  await open(`${BOX}/sent`);
  expect(el.querySelectorAll('.up-pane void-list')).toHaveLength(1);
  expect(el.querySelectorAll('.up-pane :is(table, void-table)')).toHaveLength(0);
  // Every submission is one row, also the first, which no provider has taken yet.
  const rows = [...el.querySelectorAll('.up-mail')].map((r) => ['.up-who', '.up-what', 'void-state'].map((of) => r.querySelector(of)!.textContent));
  expect(rows).toEqual([
    ['Sam Rivera', 'Invoice 4082 for December', 'Queued'],
    ['Supplier Stock', 'Reorder of A5 notebooks', 'Delayed'],
    ['Ann Example', 'Your order has shipped', 'Partially delivered'],
    ['Priya Patel', 'Welcome to Example Support', 'Delivered'],
    ['Alex Chen', 'Your return label', 'Delivered'],
    ['Bo Example', 'Refund for order 3977', 'Failed'],
    ['Ann Example', 'Opening hours over the holidays', 'Delivered'],
  ]);
  expect(el.querySelectorAll('.up-mail time')).toHaveLength(rows.length);
  expect(el.querySelectorAll('.up-unread')).toHaveLength(0);
  expect([...el.querySelectorAll('.up-mail')].map((r) => r.querySelector('a') !== null)).toEqual([false, true, true, true, true, true, true]);

  const head = el.querySelector('.up-pane header')!;
  expect([...head.querySelectorAll('void-segmented-control-item')].map((c) => c.textContent)).toEqual(['All', 'Starred']);
  expect(head.querySelector('.up-filter')!.getAttribute('aria-label')).toBe('Status');
  expect(head.querySelector<HTMLSelectElement>('.up-filter select')!.selectedOptions[0]!.textContent).toBe('All statuses');
  expect(head.querySelector('void-field')).toBeNull(); // no label above it
  expect(head.querySelectorAll('void-segmented-control, select, void-input, void-button, a').length).toBeLessThanOrEqual(4);

  el.querySelector<HTMLElement>('.up-mail a')!.click();
  await settle();
  expect(window.location.pathname).toMatch(/\/sent\/dlv_reorder$/);
  expect(el.querySelector('.up-reading')).not.toBeNull();
});

describe('sent mail', () => {
  it('is only what has the star, the words or the status that was asked for', async () => {
    const all = fixture('sent-deliveries').deliveries;
    const subs = fixture('submissions').submissions;
    answer({
      [`GET ${BOX}/deliveries`]: (c: Call) => {
        const asked = new URLSearchParams(c.path.split('?')[1]);
        const q = asked.get('q')?.toLowerCase() ?? '';
        return { deliveries: all.filter((d: any) => d.subject.toLowerCase().includes(q) && (!asked.has('starred_only') || d.is_starred)) };
      },
      [`GET ${BOX}/submissions`]: (c: Call) => {
        const state = new URLSearchParams(c.path.split('?')[1]).get('state');
        return { submissions: subs.filter((s: any) => !state || s.state === state) };
      },
    });
    await open(`${BOX}/sent`);
    const search = (value: string) => send(el.querySelector('void-input[type="search"]')!, 'void-input', { value });
    await search('order');
    expect(subjects()).toEqual(['Reorder of A5 notebooks', 'Your order has shipped', 'Refund for order 3977']);
    await status('10');
    expect(subjects()).toEqual(['Refund for order 3977']);
    await status('0');
    await search('december'); // no provider has it, so the service doesn't find it
    expect(subjects()).toEqual(['Invoice 4082 for December']);
    await search('');
    await send(el.querySelector('void-segmented-control')!, 'void-change', { value: 'starred' });
    expect(subjects()).toEqual(['Welcome to Example Support', 'Opening hours over the holidays']);
    expect(el.querySelectorAll('.up-mail void-state')).toHaveLength(2);
  });

  it('has its status also when it is older than the submissions at hand, and leaves out what was moved', async () => {
    const [, reorder, shipped] = fixture('submissions').submissions;
    const [, copy] = fixture('sent-deliveries').deliveries;
    const copies: Record<string, unknown> = {
      [`GET ${BOX}/deliveries/${copy.id}`]: { ...copy, submission_id: shipped.id },
      [`GET ${BOX}/deliveries/${reorder.delivery_id}`]: { ...copy, id: reorder.delivery_id, folder: 'DELIVERY_FOLDER_ARCHIVE' },
      [`GET ${BOX}/submissions/${shipped.id}`]: shipped,
    };
    answer({ ...copies, [`GET ${BOX}/deliveries`]: {}, [`GET ${BOX}/submissions`]: { submissions: [reorder, shipped] } });
    await open(`${BOX}/sent`);
    expect(subjects()).toEqual(['Your order has shipped']);
    answer({ [`GET ${BOX}/deliveries`]: { deliveries: [copy] }, [`GET ${BOX}/submissions`]: {} });
    await send(el.querySelector('void-input[type="search"]')!, 'void-input', { value: 'shipped' });
    expect([...el.querySelectorAll('.up-mail void-state')].map((s) => s.textContent)).toEqual(['Partially delivered']);
  });
});

it('renders submission states with void-state and uses full page width', async () => {
  const [one] = fixture('submissions').submissions;
  const states = [
    ['QUEUED', 'Queued', 'info'],
    ['DISPATCHING', 'Sending', 'info'],
    ['ACCEPTED', 'Accepted', 'info'],
    ['DEFERRED', 'Delayed', 'warning'],
    ['DELIVERED', 'Delivered', 'success'],
    ['FAILED_PERMANENT', 'Failed', 'error'],
  ] as const;
  answer({ [`GET ${BOX}/submissions`]: { submissions: states.map(([state], i) => ({ ...one, id: `sub_${i}`, state: `SUBMISSION_STATE_${state}` })) } });
  await open(`${BOX}/sent`);
  const list = el.querySelector('.up-pane void-list')!;
  expect([...list.querySelectorAll('void-state')].map((s) => [s.textContent, s.getAttribute('color')])).toEqual(states.map(([, word, color]) => [word, color]));
  expect(list.querySelectorAll('void-badge')).toHaveLength(0);

  // No view, shown here or not, asks for less than the whole width.
  const sources = Object.values(import.meta.glob<string>('../src/**/*.tsx', { eager: true, query: '?raw', import: 'default' }));
  expect(sources.length).toBeGreaterThan(0);
  const pages = sources.flatMap((s) => s.match(/<void-page(?=[\s>])[^>]*>/g) ?? []);
  expect(pages.filter((p) => !p.includes('width="full"'))).toEqual([]);
});

describe('a message', () => {
  const EVIL = [
    '<script>window.pwned = 1</script>',
    '<img src="https://tracker.example/p.gif" onerror="window.pwned = 1">',
    '<svg onload="window.pwned = 1"><use href="https://tracker.example/x.svg#a"/></svg>',
    '<iframe srcdoc="<script>window.pwned = 1</script>"></iframe>',
    '<style>@import "https://tracker.example/x.css";</style>',
    '<a href="javascript:window.pwned = 1">click</a>',
  ].join('\n');
  const ACTIVE = 'script, img, svg, iframe, style, link, object, embed, form[action], video, audio, [onerror], [onload], [srcdoc], [style*="url"]';
  const show = async (more: object) => {
    answer({ [`GET ${BOX}/deliveries/dlv_order`]: { ...fixture('delivery'), attachments: [], ...more } });
    await open(`${BOX}/inbox/dlv_order`);
  };
  const harmless = () => {
    expect(el.querySelectorAll(ACTIVE)).toHaveLength(0);
    expect((window as any).pwned).toBeUndefined();
    expect(calls.every((c) => c.path.startsWith('/'))).toBe(true);
    expect(opened).toEqual([]);
  };

  it('is text, whatever markup is in it', async () => {
    const loads = vi.spyOn(window.Image.prototype, 'src', 'set');
    await show({ body_text: EVIL, body_blocks: [], subject: EVIL, from: { address: 'x@example.org', display_name: EVIL } });
    expect(el.querySelector('void-prose')!.textContent).toBe(EVIL);
    expect(el.querySelector('h2')!.textContent).toBe(EVIL);
    expect(el.querySelector('void-prose')!.innerHTML).toContain('&lt;script&gt;');
    expect(text()).toContain('Shown as plain text for safety.');
    harmless();
    expect(loads).not.toHaveBeenCalled();
  });

  it('is text in its blocks too', async () => {
    const spans = [{ text: EVIL }, { emphasis: { strong: true, spans: [{ text: EVIL }] } }, { link: { href: 'https://shop.example.com/', text: EVIL } }];
    await show({ body_blocks: [{ paragraph: { spans } }, { quote: { blocks: [{ list: { ordered: true, items: [{ blocks: [{ paragraph: { spans } }] }] } }] } }] });
    expect(el.querySelectorAll('void-prose a')).toHaveLength(2);
    expect(el.querySelector('void-prose blockquote ol li strong')!.textContent).toBe(EVIL);
    harmless();
  });

  it('shows where a link goes, and opens it outside', async () => {
    await show({});
    const link = el.querySelector<HTMLAnchorElement>('void-prose a')!;
    expect([link.textContent, link.getAttribute('href'), link.target, link.rel, link.title]).toEqual([
      'the order',
      'https://shop.example.com/orders/17',
      '_blank',
      'noopener noreferrer',
      'Opens outside WorkFort',
    ]);
    expect(el.querySelector('void-prose')!.textContent).toContain('(https://shop.example.com/orders/17)');
    expect([...el.querySelectorAll('void-prose > *')].map((e) => e.tagName)).toEqual(['P', 'P', 'UL', 'BLOCKQUOTE']);
  });

  it.each(['javascript:alert(1)', 'data:text/html,x', 'HTTPS://example.com/', 'https://user@example.com/', '//example.com', 'https://a\\b.com/'])(
    'shows its text instead of blocks with the link %s',
    async (href) => {
      await show({ body_blocks: [{ paragraph: { spans: [{ link: { href, text: 'click' } }] } }] });
      expect(el.querySelector('void-prose a')).toBeNull();
      expect(el.querySelector('void-prose')!.textContent).toContain('where is my order? See https://shop.example.com');
    },
  );

  it('keeps the checks of the sender closed', async () => {
    await show({});
    const checks = el.querySelector('.up-reading void-collapsible')!;
    expect(checks.hasAttribute('open')).toBe(false);
    expect(checks.textContent).toBe('Sender checksSPFPassDKIMPassDMARCSoft fail');
  });

  it('is changed at the revision that is shown, and again after a conflict', async () => {
    let tries = 0;
    answer({ [`PATCH ${BOX}/deliveries/dlv_order`]: () => (tries++ === 0 ? problem(409, 'revision_conflict') : fixture('delivery')) });
    await open(`${BOX}/inbox/dlv_order`);
    await choose('Mark read');
    expect(sent('PATCH', /dlv_order/).map((c) => c.body)).toEqual(Array(2).fill({ expected_revision: '1', is_read: true }));
    await choose('Move to trash');
    expect(calls.findLast((c) => c.method === 'PATCH')!.body).toEqual({ expected_revision: '1', folder: 'DELIVERY_FOLDER_TRASH' });
    expect(window.location.pathname).toBe('/forts/home/uplink/mailboxes/mbx_support/inbox');
  });
});

describe('an attachment', () => {
  const LINK = `POST ${BOX}/deliveries/dlv_order/attachments/att_receipt/download-link`;
  const link = (n: number, expires: string) => ({ url: `https://storage.example.net/r${n}?sig=${n}`, expires_at: expires });

  it('is opened from the storage, with a new link once the first has expired', async () => {
    let n = 0;
    answer({ [LINK]: () => link(++n, `2026-12-21T12:0${n * 4}:00Z`) });
    await open(`${BOX}/inbox/dlv_order`);
    expect(buttons('Download')).toHaveLength(1);
    expect(text()).toContain('Attachment removed');
    await press('Download');
    await press('Download'); // still valid
    expect(opened).toEqual([link(1, '').url, link(1, '').url]);
    expect(n).toBe(1);
    await settle(5 * 60_000);
    await press('Download');
    expect(opened).toHaveLength(2);
    expect(text()).toContain('Download link expired.');
    await press('Get new link');
    expect(opened.at(-1)).toBe(link(2, '').url);
    expect(text()).not.toContain('Download link expired.');
    expect(calls.every((c) => c.path.startsWith('/'))).toBe(true); // the page itself fetches no file
  });

  it.each(['http://storage.example.net/r', 'javascript:alert(1)', '/v1/files/r'])('is not opened from %s', async (url) => {
    answer({ [LINK]: { url, expires_at: '2026-12-21T13:00:00Z' } });
    await open(`${BOX}/inbox/dlv_order`);
    await press('Download');
    expect(opened).toEqual([]);
    expect(text()).toContain('Unable to load right now. Try again.');
  });
});

describe('a draft', () => {
  const DRAFT = `${BOX}/drafts/drf_mine`;
  const at = (revision: number, more: object = {}) => ({ ...fixture('draft-editing'), revision: String(revision), snapshot_hash: `snap-${revision}`, ...more });
  const choose = async (...names: string[]) => {
    const input = el.querySelector<HTMLInputElement>('input[type="file"]')!;
    const file = (n: string) => {
      const f = new File([`bytes of ${n}`], n, { type: 'text/plain' });
      // jsdom has no File.arrayBuffer.
      return Object.assign(f, { arrayBuffer: async () => new TextEncoder().encode(`bytes of ${n}`).buffer });
    };
    Object.defineProperty(input, 'files', { configurable: true, value: names.map(file) });
    input.dispatchEvent(new Event('change', { bubbles: true }));
    // Hashing doesn't go by the fake clock.
    for (let i = 0; i < 20; i++) {
      await new Promise<void>((done) => later(done, 1));
      await settle(10);
    }
  };

  it('is created, then changed at its revision', async () => {
    answer({ [`POST ${BOX}/drafts`]: [201, at(1)], [`PUT ${DRAFT}`]: at(2) });
    await open();
    await press('Compose');
    await type('To', '"Example, Ann" <ann@example.org>; bo@example.net');
    await type('Subject', 'Hi');
    await write('One\nTwo');
    await press('Save draft');
    expect(sent('POST', `${BOX}/drafts`)[0]!.body).toEqual({
      sender_identity_id: 'snd_support',
      to: [{ address: 'ann@example.org', display_name: 'Example, Ann' }, { address: 'bo@example.net' }],
      subject: 'Hi',
      body_text: 'One\nTwo',
    });
    expect(window.location.pathname).toBe('/forts/home/uplink/mailboxes/mbx_support/drafts/drf_mine');
    await press('Save draft'); // nothing changed
    expect(sent('PUT', DRAFT)).toHaveLength(0);
    await type('Subject', 'Hello');
    await press('Save draft');
    expect(sent('PUT', DRAFT)[0]!.body).toMatchObject({ expected_revision: '1', subject: 'Hello' });
  });

  it('answers a message', async () => {
    answer({ [`POST ${BOX}/drafts`]: [201, at(1)] });
    await open(`${BOX}/inbox/dlv_order`);
    await press('Reply');
    await press('Save draft');
    expect(sent('POST', `${BOX}/drafts`)[0]!.body).toMatchObject({
      to: [{ address: 'ann@example.org', display_name: 'Ann Example' }],
      subject: 'Re: Question about my order',
      in_reply_to_delivery_id: 'dlv_order',
    });
  });

  it('is reviewed with its formatting, and never as markup', async () => {
    const html = '<p>Hello <b>Ann</b><img src=x onerror=alert(1)></p><p><a href="https://example.org/t">Track it</a> <a href="javascript:x()">not this</a></p>';
    const show = async (body_text: string) => {
      unmount(el);
      answer({ [`GET ${BOX}/drafts/drf_answer`]: { ...fixture('draft-review'), body_html: html, body_text } });
      await open(`${BOX}/review/drf_answer`);
      return [...el.querySelectorAll('.up-message void-prose')].map((e) => e.innerHTML);
    };
    const formatted = '<p>Hello <b>Ann</b></p><p><a href="https://example.org/t" target="_blank" rel="noopener noreferrer">Track it</a> (https://example.org/t) not this</p>';
    expect(await show('Hello Ann\n\nTrack it (https://example.org/t) not this')).toEqual([formatted]);
    // The plain part goes out too, so what only it says is shown.
    expect(await show('Hello Ann, pay 100')).toEqual([formatted, 'Hello Ann, pay 100']);
  });

  it('gets files one after the other, straight to the storage', async () => {
    let revision = 2;
    const headers = { 'content-type': 'text/plain', 'x-amz-checksum-sha256': 'c3Vt', 'if-none-match': '*' };
    answer({
      [`POST ${DRAFT}/attachments/upload-intent`]: () => [
        201,
        { attachment_id: `att_${revision}`, upload_url: `https://storage.example.net/up${revision}?sig=1`, expires_at: '2026-12-21T12:10:00Z', required_headers: headers },
      ],
      'PUT https://storage.example.net/up2': [200, {}],
      'PUT https://storage.example.net/up3': [200, {}],
      [`POST ${DRAFT}/attachments/att_2/finalize`]: () => at(++revision),
      [`POST ${DRAFT}/attachments/att_3/finalize`]: () => at(++revision),
    });
    await open(`${BOX}/drafts/drf_mine`);
    await choose('a.txt', 'b.txt');
    const steps = calls.filter((c) => c.method !== 'GET');
    expect(steps.map((c) => c.path.split('/').at(-1))).toEqual(['upload-intent', 'up2?sig=1', 'finalize', 'upload-intent', 'up3?sig=1', 'finalize']);
    expect(steps[0]!.body).toEqual({
      expected_revision: '2',
      filename: 'a.txt',
      media_type: 'text/plain',
      size_bytes: '14',
      sha256: expect.stringMatching(/^[0-9a-f]{64}$/),
    });
    expect(steps[1]!.init).toEqual({ method: 'PUT', credentials: 'omit', headers, body: expect.any(File) });
    expect((steps[1]!.init.body as File).name).toBe('a.txt');
    expect(steps.filter((c) => c.body?.expected_revision).map((c) => c.body.expected_revision)).toEqual(['2', '2', '3', '3']);
  });

  it('is not finished when the storage refuses the file', async () => {
    answer({
      [`POST ${DRAFT}/attachments/upload-intent`]: [201, { attachment_id: 'att_1', upload_url: 'https://storage.example.net/up' }],
      'PUT https://storage.example.net/up': [403, {}],
    });
    await open(`${BOX}/drafts/drf_mine`);
    await choose('a.txt');
    expect(sent('POST', /finalize/)).toHaveLength(0);
    expect(text()).toContain('Unable to load right now. Try again.');
  });

  it('human draft sends in one click without confirmation modal', async () => {
    answer({ [`POST ${DRAFT}/submit`]: [202, fixture('submissions').submissions[0]] });
    await open(`${BOX}/drafts/drf_mine`);
    await press('Send message');
    expect(el.querySelector('void-dialog')).toBeNull();
    expect(sent('POST', `${DRAFT}/submit`).map((c) => c.body)).toEqual([
      { expected_revision: '2', expected_snapshot_hash: 'snap-2', confirm: true, idempotency_key: expect.stringMatching(/.{16,}/) },
    ]);
    expect(sent('PUT', DRAFT)).toHaveLength(0);
    expect(window.location.pathname).toBe('/forts/home/uplink/mailboxes/mbx_support/sent');
  });

  it('is saved before it is sent, with what was just written', async () => {
    answer({ [`PUT ${DRAFT}`]: at(3, { subject: 'Newer' }), [`POST ${DRAFT}/submit`]: [202, fixture('submissions').submissions[0]] });
    await open(`${BOX}/drafts/drf_mine`);
    await type('Subject', 'Newer');
    await press('Send message');
    expect(sent('PUT', DRAFT)[0]!.body).toMatchObject({ expected_revision: '2', subject: 'Newer' });
    expect(sent('POST', `${DRAFT}/submit`).map((c) => c.body)).toEqual([expect.objectContaining({ expected_revision: '3', expected_snapshot_hash: 'snap-3' })]);
  });

  it('is sent only once, also when the answer got lost', async () => {
    let tries = 0;
    answer({ [`POST ${DRAFT}/submit`]: () => (tries++ === 0 ? new Error('connection lost') : [202, fixture('submissions').submissions[0]]) });
    await open(`${BOX}/drafts/drf_mine`);
    await press('Send message');
    expect(text()).toContain('Unable to load right now. Try again.');
    await press('Send message');
    const [one, two] = sent('POST', `${DRAFT}/submit`).map((c) => c.body);
    expect(two).toEqual(one);
    expect(window.location.pathname).toBe('/forts/home/uplink/mailboxes/mbx_support/sent');
  });

  it('of an agent has to go through review, whoever edits it', async () => {
    answer({ [`GET ${DRAFT}`]: at(2, { author: { kind: 'agent', id: 'agt_helper' } }) });
    await open(`${BOX}/drafts/drf_mine`);
    expect(text()).toContain('Drafted by agent');
    expect(buttons('Send message')).toHaveLength(0);
    answer({ [`POST ${DRAFT}/request-review`]: at(3) });
    await press('Request review');
    expect(sent('POST', `${DRAFT}/request-review`)[0]!.body).toEqual({ expected_revision: '2', expected_snapshot_hash: 'snap-2' });
  });

  it("doesn't overwrite what someone else changed", async () => {
    answer({ [`PUT ${DRAFT}`]: problem(409, 'revision_conflict') });
    await open(`${BOX}/drafts/drf_mine`);
    await type('Subject', 'Mine');
    await press('Save draft');
    expect(text()).toContain('This draft changed. Reload to review the latest version.');
    expect(disabled('Save draft')).toBe(true);
    answer({ [`GET ${DRAFT}`]: at(5, { subject: 'Theirs' }) });
    await press('Reload');
    expect(text()).not.toContain('This draft changed.');
    expect((field('Subject') as any).value).toBe('Theirs');
  });

  it('says when sending is paused', async () => {
    answer({ [`GET ${BOX}/quota`]: { mailbox_id: 'mbx_support', throttle_state: 'THROTTLE_STATE_MAILBOX_QUOTA_EXHAUSTED' } });
    await open(`${BOX}/drafts/new`);
    expect(text()).toContain('Sending is paused until quota resets.');
  });
});

describe('the review queue', () => {
  const DRAFT = `${BOX}/drafts/drf_answer`;
  const approve = () => press('Approve and send');

  it('asks only for drafts that wait', async () => {
    await open(`${BOX}/review`);
    expect(sent('GET', `${BOX}/drafts`)[0]!.path).toContain('status=DRAFT_STATUS_PENDING_REVIEW');
    expect(text()).toContain('Drafted by agent');
  });

  it('shows everything that is sent, and sends that', async () => {
    answer({ [`POST ${DRAFT}/submit`]: [202, fixture('submissions').submissions[0]] });
    await open(`${BOX}/review/drf_answer`);
    for (const part of ['Example Support <support@example.com>', 'Ann Example <ann@example.org>', 'your order ships on Monday.', 'label.pdf'])
      expect(text()).toContain(part);
    await approve();
    expect(el.querySelector('void-dialog')).toBeNull();
    expect(sent('POST', `${DRAFT}/submit`)[0]!.body).toMatchObject({ expected_revision: '4', expected_snapshot_hash: 'snap-4', confirm: true });
  });

  it.each(['revision_conflict', 'snapshot_conflict', 'state_conflict'])('reloads after %s before anything can be sent', async (code) => {
    answer({ [`POST ${DRAFT}/submit`]: problem(409, code) });
    await open(`${BOX}/review/drf_answer`);
    await approve();
    expect(text()).toContain('This draft changed. Reload to review the latest version.');
    expect(disabled('Approve and send')).toBe(true);
    answer({ [`GET ${DRAFT}`]: { ...fixture('draft-review'), revision: '7', snapshot_hash: 'snap-7' } });
    await press('Reload');
    await approve();
    expect(sent('POST', `${DRAFT}/submit`).at(-1)!.body).toMatchObject({ expected_revision: '7', expected_snapshot_hash: 'snap-7' });
  });

  it('can not be approved once it changed', async () => {
    online();
    await open(`${BOX}/review/drf_answer`);
    Socket.all[0]!.onmessage!({ data: JSON.stringify(event('DRAFT_UPDATED', 'drf_answer', '5')) });
    await settle();
    expect(text()).toContain('This draft changed.');
    expect(disabled('Approve and send')).toBe(true);
    await approve();
    expect(sent('POST', `${DRAFT}/submit`)).toHaveLength(0);
  });

  it('says when the caller may not approve', async () => {
    answer({ [`POST ${DRAFT}/submit`]: problem(403, 'permission_denied') });
    await open(`${BOX}/review/drf_answer`);
    await approve();
    expect(text()).toContain('You do not have access to this action.');
  });
});

describe('live events', () => {
  // The inbox asks for each of its parts; this counts the one for all of it.
  const lists = () => sent('GET', `${BOX}/deliveries`).filter((c) => !c.path.includes('_only=')).length;

  it('reload what they are about', async () => {
    online();
    await open();
    const [socket] = Socket.all;
    expect(socket!.url.pathname + socket!.url.search).toBe(`${API}/events/stream?mailbox_id=mbx_support`);
    socket!.onopen!();
    await settle();
    const before = lists();
    socket!.onmessage!({ data: JSON.stringify(event('DELIVERY_CREATED', 'dlv_new')) });
    socket!.onmessage!({ data: JSON.stringify(event('DELIVERY_UPDATED', 'dlv_new')) });
    await settle();
    expect(lists()).toBe(before + 1);
    socket!.onmessage!({ data: JSON.stringify(event('DRAFT_UPDATED', 'drf_mine')) });
    await settle();
    expect(lists()).toBe(before + 1);
  });

  it('go on after the last one when the connection comes back', async () => {
    online();
    await open();
    Socket.all[0]!.onopen!();
    Socket.all[0]!.onmessage!({ data: JSON.stringify(event('DELIVERY_CREATED', 'dlv_new', '1', 'cur_1')) });
    await settle();
    expect(text()).not.toContain('Reconnecting...');
    const before = lists();
    const missed: Record<string, unknown> = { cur_1: { events: [event('DELIVERY_CREATED', 'dlv_b', '1', 'cur_2')], next_cursor: 'cur_2' } };
    answer({ 'GET /events': (c: Call) => missed[new URLSearchParams(c.path.split('?')[1]).get('after_cursor')!] ?? { next_cursor: 'cur_2' } });
    Socket.all[0]!.onclose!();
    await settle(10);
    expect(text()).toContain('Reconnecting...');
    await settle(2_000);
    expect(lists()).toBe(before + 1);
    expect(Socket.all).toHaveLength(2);
    expect(Socket.all[1]!.url.searchParams.get('after_cursor')).toBe('cur_2');
    Socket.all[1]!.onopen!();
    await settle();
    expect(text()).not.toContain('Reconnecting...');
  });

  it('read everything again when the cursor is too old', async () => {
    online();
    await open();
    Socket.all[0]!.onopen!();
    Socket.all[0]!.onmessage!({ data: JSON.stringify(event('DRAFT_UPDATED', 'drf_mine', '1', 'cur_old')) });
    await settle();
    const before = lists();
    answer({ 'GET /events': problem(410, 'cursor_expired') });
    Socket.all[0]!.onclose!();
    await settle(2_000);
    expect(Socket.all).toHaveLength(2);
    expect(Socket.all[1]!.url.searchParams.has('after_cursor')).toBe(false);
    expect(lists()).toBe(before); // not before the new stream is there, or changes in between get lost
    Socket.all[1]!.onopen!();
    await settle();
    expect(lists()).toBe(before + 1);
    expect(text()).not.toContain('Reconnecting...');
  });

  it('end when the mailbox is closed to the caller', async () => {
    online();
    await open();
    Socket.all[0]!.onopen!();
    answer({ 'GET /events': problem(404, 'not_found') });
    Socket.all[0]!.onclose!();
    await settle(120_000);
    expect(Socket.all).toHaveLength(1);
  });
});

describe('quarantine', () => {
  it.each([
    ['REPROCESSED', 'Message routed.'],
    ['STILL_UNROUTABLE', 'Still unroutable.'],
    ['REJECTED', 'Message rejected.'],
  ])('says %s', async (outcome, words) => {
    answer({ 'POST /quarantine/qrt_1/reprocess': { quarantine_id: 'qrt_1', outcome: `REPROCESS_OUTCOME_${outcome}` } });
    await open('/quarantine');
    expect([...el.querySelectorAll('th')].map((t) => t.textContent)).toEqual(['Subject', 'From', 'Received', 'Reason', 'Actions']);
    await press('Reprocess');
    expect(calls.find((c) => c.method === 'POST')!.body).toEqual({ expected_revision: '1', idempotency_key: expect.any(String) });
    expect(el.querySelector('void-toast')!.textContent).toBe(words);
  });

  it('discards after a question', async () => {
    answer({ 'POST /quarantine/qrt_1/discard': [204, null] });
    await open('/quarantine');
    await press('Discard');
    expect(sent('POST', /discard/)).toHaveLength(0);
    await submit();
    expect(sent('POST', /discard/)[0]!.body).toEqual({ expected_revision: '1' });
    expect(el.querySelector('void-dialog')).toBeNull();
  });

  it('quarantine admin can inspect a message and release it to a chosen mailbox', async () => {
    const most = () => {
      for (const row of el.querySelectorAll('void-actions, void-dialog-actions')) {
        const pressed = [...row.querySelectorAll('void-button, a, select')].filter((c) => !c.closest('void-dropdown-menu-content'));
        expect(pressed.length, row.outerHTML).toBeLessThanOrEqual(4);
      }
    };
    const message = { ...fixture('quarantined-message'), body_text: 'Hello <img src=x onerror=alert(1)>' };
    const mailboxes = fixture('mailboxes');
    const closed = { ...mailboxes.mailboxes[0], id: 'mbx_closed', name: 'Closed' };
    delete closed.unread_count; // managed, not read
    mailboxes.mailboxes.push(closed);
    let refuse = true;
    answer({
      'GET /quarantine/qrt_1': message,
      'GET /mailboxes': mailboxes,
      'POST /quarantine/qrt_1/reprocess': () => (refuse ? problem(403, 'permission_denied') : { quarantine_id: 'qrt_1', outcome: 'REPROCESS_OUTCOME_REPROCESSED' }),
    });
    await open('/quarantine');
    const row = el.querySelector('tbody tr')!;
    expect(row.textContent).toContain('Delivery question');
    expect(row.textContent).toContain('Kim <kim@example.org>');
    expect(row.querySelector('a')!.getAttribute('href')).toBe('/forts/home/uplink/quarantine/qrt_1');
    expect([...row.querySelectorAll('void-actions void-button')].map((b) => b.textContent!.trim())).toEqual(['View', 'Reprocess', 'Discard']);
    most();

    await press('View');
    expect(window.location.pathname).toBe('/forts/home/uplink/quarantine/qrt_1');
    for (const shown of ['Delivery question', 'support@example.com', 'Lee <lee@example.org>', 'Claimed recipients', 'order.pdf', 'Hello <img src=x onerror=alert(1)>'])
      expect(text()).toContain(shown);
    expect(el.querySelector('img')).toBeNull();
    expect(buttons('Download')).toHaveLength(0);
    const bar = [...buttons('Release to mailbox')[0]!.closest('void-actions')!.querySelectorAll('void-button')].map((b) => b.getAttribute('aria-label') ?? b.textContent!.trim());
    expect(bar).toEqual(['Release to mailbox', 'Reprocess', 'More actions']);
    expect([...el.querySelectorAll('void-actions void-dropdown-menu-item')].map((i) => i.textContent!.trim())).toEqual(['Discard']);
    most();

    await press('Release to mailbox');
    expect(dialog().querySelector('void-dialog-title')!.textContent).toBe('Release quarantined message');
    most();
    await submit(); // without a mailbox it does nothing
    expect(sent('POST', /reprocess/)).toHaveLength(0);
    const choice = field('Destination mailbox') as HTMLSelectElement;
    expect([...choice.options].map((o) => o.value)).not.toContain('mbx_closed');
    choice.value = 'mbx_support';
    await send(choice, 'change');
    await submit();
    expect(dialog().textContent).toContain('You do not have access to this action.');
    refuse = false;
    await submit();
    const [first, second] = sent('POST', /reprocess/);
    expect(second!.body).toEqual({ expected_revision: '1', idempotency_key: expect.any(String), target_mailbox_id: 'mbx_support' });
    expect(second!.body).toEqual(first!.body); // the same request again
    expect(el.querySelector('void-toast')!.textContent).toBe('Message released.');
    expect(window.location.pathname).toBe('/forts/home/uplink/quarantine');
    expect(el.querySelector('void-dialog')).toBeNull();
  });

  it('is discarded from its own page too', async () => {
    answer({ 'POST /quarantine/qrt_1/discard': [204, null] });
    await open('/quarantine/qrt_1');
    await choose('Discard');
    expect(sent('POST', /discard/)).toHaveLength(0);
    await submit();
    expect(sent('POST', /discard/)).toHaveLength(1);
    expect(window.location.pathname).toBe('/forts/home/uplink/quarantine');
  });
});

describe('settings', () => {
  const nav = () => [...el.querySelectorAll(':is(.up-folders, .up-utilities) a .up-label')].map((e) => e.textContent);
  const tabs = () => inRow('void-tabs-trigger', 'More settings');

  it('are there only for those who may use them', async () => {
    const no = problem(403, 'permission_denied');
    answer({ 'GET /providers': no, 'GET /quarantine': no, 'GET /mailboxes/mbx_helper/send-authorizations': no });
    await open();
    expect(nav()).toEqual(['Inbox', 'Sent', 'Drafts', 'Review', 'Archive', 'Trash']);
    unmount(el);
    const list = fixture('mailboxes');
    delete list.mailboxes[1].unread_count; // managed, not read, so its agent isn't theirs to decide about
    answer({ 'GET /mailboxes': list });
    await open('/settings');
    expect(tabs()).toEqual(['Mailboxes']);
  });

  it('never ask for a key, and keep a secret reference that did not change', async () => {
    answer({ 'PATCH /providers/con_main': fixture('providers').connections[0] });
    await open('/settings');
    expect(tabs()).toEqual(['Providers', 'Domains', 'Senders', 'Mailboxes', 'Suppressions', 'Agent sending']);
    await press('Main');
    expect(el.querySelector('void-field-helper')!.textContent).toBe('Enter a secret reference name, never a raw key.');
    await type('Daily limit', '');
    await submit();
    expect(sent('PATCH', '/providers/con_main')[0]!.body).toEqual({
      expected_revision: '2',
      name: 'Main',
      enabled: true,
      fort_daily_recipient_cap: {},
      fort_monthly_recipient_cap: {},
    });
  });

  it('delete only after a question, and save nothing then', async () => {
    answer({ 'DELETE /domains/dom_example': [204, null], 'PATCH /domains/dom_example': fixture('domains').domains[0] });
    await open('/settings?tab=domains');
    await press('example.com');
    await press('Delete');
    expect(sent('DELETE', /domains/)).toHaveLength(0);
    const [, question] = el.querySelectorAll('void-dialog');
    await send(question!.querySelector('form')!, 'submit');
    expect(calls.filter((c) => c.method !== 'GET').map((c) => `${c.method} ${c.path}`)).toEqual(['DELETE /domains/dom_example?expected_revision=2']);
    expect(el.querySelector('void-dialog')).toBeNull();
  });

  it('delete a provider from its row, and read the list again', async () => {
    let gone = false;
    answer({
      'DELETE /providers/con_main': () => ((gone = true), [204, null]),
      'GET /providers': () => (gone ? { connections: [] } : fixture('providers')),
    });
    await open('/settings');
    await press('Delete');
    expect(gone).toBe(false);
    await submit();
    expect(sent('DELETE', /providers/).map((c) => c.path)).toEqual(['/providers/con_main?expected_revision=2']);
    expect(el.querySelector('void-dialog')).toBeNull();
    expect(buttons('Main')).toHaveLength(0);
  });

  it('renders usage bar when limit is set and plain count when unlimited', async () => {
    const quota = (more: object) => answer({ 'GET /providers/con_main/quota': { ...fixture('provider-quota'), ...more } });
    const shown = (label: string) => [...dialog().querySelectorAll('dl > div')].find((d) => d.querySelector('dt')!.textContent === label)?.querySelector('dd');
    const bar = (label: string) => {
      const found = shown(label)!.querySelector('void-progress');
      return found && ['value', 'max', 'aria-label'].map((name) => found.getAttribute(name) ?? String((found as any)[name]));
    };
    quota({ fort_daily_used: '40', fort_daily_cap: '100', fort_monthly_used: '40' });
    await open('/settings');
    await press('Main');
    expect(shown('Sent today')!.textContent).toBe('40 / 100');
    expect(shown('Sent today')!.querySelector('.up-used')!.textContent).toBe('40');
    expect(bar('Sent today')).toEqual(['40', '100', 'Sent today']);
    expect(shown('Sent this month')!.textContent).toBe('40'); // and no "Unlimited"
    expect(bar('Sent this month')).toBeNull();
    await press('Cancel');

    // Nothing may be sent at all, and nothing is known.
    quota({ fort_daily_used: '0', fort_daily_cap: '0', fort_monthly_used: undefined });
    await press('Main');
    expect(shown('Sent today')!.textContent).toBe('0 / 0');
    expect(bar('Sent today')!.slice(0, 2)).toEqual(['1', '1']);
    expect(shown('Sent this month')).toBeUndefined();
    unmount(el);

    // A rule of an agent, with limits and without.
    const RULES = '/mailboxes/mbx_helper/send-authorizations';
    const [rule] = fixture('send-authorizations').authorizations;
    answer({ [`GET ${RULES}/asa_now/usage`]: { authorization_id: 'asa_now', hourly_used: '40', daily_used: '40' } });
    for (const [limits, hour, bars] of [
      [{ mode: 'AGENT_SEND_LIMIT_MODE_LIMITED', hourly_recipient_limit: '100' }, '40 / 100', 1],
      [{ mode: 'AGENT_SEND_LIMIT_MODE_UNLIMITED' }, '40', 0],
    ] as const) {
      answer({ [`GET ${RULES}`]: { authorizations: [{ ...rule, limits }] } });
      await open('/settings?tab=sending');
      await press('helper@example.com');
      expect(shown('Sent this hour')!.textContent).toBe(hour);
      expect(shown('Sent today')!.textContent).toBe('40');
      expect(dialog().querySelectorAll('void-progress')).toHaveLength(bars);
      unmount(el);
    }

    quota({ fort_daily_used: '1000', fort_daily_cap: '2400', fort_monthly_used: '12000' });
    await open('/settings');
    await press('Main');
    expect(shown('Sent today')!.textContent).toBe('1,000 / 2,400');
    expect(bar('Sent today')!.slice(0, 2)).toEqual(['1000', '2400']);
    expect(shown('Sent this month')!.textContent).toBe('12,000');
    for (const label of ['Daily limit', 'Monthly limit']) expect(el.querySelector(`void-field[label="${label}"] void-field-helper`)!.textContent).toBe('Optional Uplink send cap. Leave blank for no Uplink limit.');
  });

  it('verify one direction at a time', async () => {
    const [domain] = fixture('domains').domains;
    answer({ 'POST /domains/dom_example/verify': { ...domain, revision: '3' } });
    await open('/settings?tab=domains');
    await press('example.com');
    expect(disabled('Verify inbound')).toBe(true); // it has no connection
    await press('Verify outbound');
    expect(sent('POST', '/domains/dom_example/verify')[0]!.body).toEqual({ direction: 'MAIL_DIRECTION_OUTBOUND', expected_revision: '2' });
  });

  it('filter suppressions on the server', async () => {
    await open('/settings?tab=suppressions');
    await send(el.querySelector('void-input[type="search"]')!, 'void-input', { value: 'gone@example.org' });
    expect(calls.at(-1)!.path).toContain('address=gone%40example.org');
  });
});

describe('agent sending', () => {
  const HELPER = '/mailboxes/mbx_helper';
  const RULES = `${HELPER}/send-authorizations`;
  const rule = (more: object = {}) => ({ ...fixture('send-authorizations').authorizations[0], ...more });
  const tabs = () => inRow('void-tabs-trigger', 'More settings');
  const show = () => open('/settings?tab=sending');
  const pick = async (label: string, option: string) => {
    const select = field(label) as HTMLSelectElement;
    select.value = [...select.options].find((o) => o.textContent === option)!.value;
    select.dispatchEvent(new Event('change', { bubbles: true }));
    await settle();
  };
  const chosen = (label: string) => (field(label) as HTMLSelectElement).selectedOptions[0]!.textContent;
  const has = (label: string) => el.querySelector(`void-field[label="${label}"]`) !== null;
  const blocked = () => ([...dialog().querySelectorAll('void-button')].find((b) => b.textContent!.trim() === 'Save rule') as any).disabled as boolean;
  const ADVICE = 'Unrestricted sending lets this agent email without review or limits. You can revoke it anytime.';
  const made = { [`POST ${RULES}`]: () => [201, rule()], [`PUT ${RULES}/asa_now`]: () => rule({ revision: '4' }) };

  it('is there only for those who may decide about an agent', async () => {
    const no = problem(403, 'permission_denied');
    answer({ 'GET /providers': no, 'GET /quarantine': no });
    await show();
    expect(tabs()).toEqual(['Agent sending']);
    expect(sent('GET', RULES)[0]!.path).toBe(`${RULES}?page_size=1`);
    expect(sent('GET', `${BOX}/send-authorizations`)).toHaveLength(1); // a person's mailbox is asked about too
    unmount(el);
    answer({ [`GET ${RULES}`]: no });
    await show();
    expect(tabs()).toEqual([]);
    expect(text()).toContain('You do not have access to this action.');
  });

  it('is found on any mailbox of the page, and stays', async () => {
    const mailboxes = Array.from({ length: 12 }, (_, i) => ({ ...fixture('agent-mailbox'), id: `mbx_${i}`, assigned_agent_id: `agt_${i}` }));
    answer({ 'GET /mailboxes': { mailboxes }, 'GET /mailboxes/mbx_0': mailboxes[0], 'GET /mailboxes/mbx_7': mailboxes[7] });
    for (const m of mailboxes) answer({ [`GET /mailboxes/${m.id}/send-authorizations`]: m.id === 'mbx_7' ? {} : problem(403, 'permission_denied') });
    await show();
    expect(tabs()).toContain('Agent sending');
    expect((field('Mailbox') as HTMLSelectElement).value).toBe('mbx_7');
    expect(sent('GET', '/mailboxes/mbx_10/send-authorizations')).toHaveLength(0); // found before
    expect(text()).toContain('No agent sending rules yet. Agents only write drafts by default.');
  });

  it('lists the rules, and every mailbox that can be read', async () => {
    await show();
    expect([...(field('Mailbox') as HTMLSelectElement).options].map((o) => (o as HTMLOptionElement).value)).toEqual(['mbx_support', 'mbx_helper']);
    const rows = [...el.querySelectorAll('tbody tr')].map((r) => [...r.querySelectorAll('td')].map((d) => d.textContent));
    expect(rows).toEqual([
      ['helper@example.com', 'agt_helper', 'helper@example.com', 'ann@example.org, bo@example.net', 'Hourly limit: 10Daily limit: 50', 'Active', 'ann', 'Revoke rule'],
      ['helper@example.com', 'agt_helper', 'helper@example.com', 'Any recipient', 'No Uplink limit', 'Revoked', 'ann', ''],
    ]);
  });

  it("manages the rules of a person's mailbox, for an agent that is named", async () => {
    const TEAM = `${BOX}/send-authorizations`;
    let rules: object[] = [];
    const its = (more: object = {}) => rule({ mailbox_id: 'mbx_support', agent_id: 'agt_writer', ...more });
    answer({
      [`GET ${TEAM}`]: () => ({ authorizations: rules }),
      [`POST ${TEAM}`]: () => [201, (rules = [its()])[0]],
      [`PUT ${TEAM}/asa_now`]: () => (rules = [its({ revision: '4' })])[0],
      [`POST ${TEAM}/asa_now/revoke`]: () => (rules = [its({ revision: '5', state: 'AGENT_SEND_AUTHORIZATION_STATE_REVOKED' })])[0],
      [`GET ${TEAM}/asa_now/usage`]: { hourly_used: '1', daily_used: '2' },
      [`GET ${RULES}`]: problem(403, 'permission_denied'), // no agent's mailbox is theirs to decide about
    });
    await show();
    const box = field('Mailbox') as HTMLSelectElement;
    expect(box.value).toBe('mbx_support');
    expect([...box.options].map((o) => o.value)).toContain('mbx_support');
    await press('Allow agent sending');
    await pick('Recipients', 'Any recipient');
    await pick('Sending limits', 'No Uplink limit');
    if (!(field('Sender') as HTMLSelectElement).value) await pick('Sender', (field('Sender') as HTMLSelectElement).options[1]!.textContent!);
    expect(blocked()).toBe(true); // nobody is named yet
    await type('Agent', ' agt_writer ');
    expect(blocked()).toBe(false);
    await submit();
    expect(sent('POST', TEAM)[0]!.body).toMatchObject({ agent_id: 'agt_writer' });
    expect(el.querySelector('tbody')!.textContent).toContain('agt_writer');

    await send(el.querySelector('tbody void-button')!, 'void-click');
    expect(has('Agent')).toBe(false); // it never changes
    expect(dialog().textContent).toContain('agt_writer');
    await type('Hourly limit', '7');
    await submit();
    expect(sent('PUT', `${TEAM}/asa_now`)[0]!.body).toMatchObject({ expected_revision: '3', limits: { hourly_recipient_limit: '7' } });

    await press('Revoke rule', el.querySelector('tbody')!);
    await submit();
    expect(sent('POST', `${TEAM}/asa_now/revoke`)).toHaveLength(1);
    expect(el.querySelector('tbody')!.textContent).toContain('Revoked');
  });

  it('starts with the safer choice, and saves addresses as they are shown', async () => {
    answer(made);
    await show();
    await press('Allow agent sending');
    expect([chosen('Sender'), chosen('Recipients'), chosen('Sending limits')]).toEqual([
      'helper@example.com',
      'Only approved addresses (Recommended)',
      'Set sending limits (Recommended)',
    ]);
    expect((field('Reply-To') as any).value).toBe('helper@example.com');
    expect(dialog().textContent).not.toContain(ADVICE);
    expect(el.querySelector('void-field[label="Approved addresses"] void-field-helper')!.textContent).toBe('One email address per line. Addresses are saved in lowercase.');
    expect(blocked()).toBe(true); // nobody is approved, and there is no limit
    await type('Approved addresses', 'Ann@Example.org\nBO@example.net\nann@example.org');
    expect(blocked()).toBe(true);
    await send(field('Approved addresses'), 'void-change', { value: 'Ann@Example.org\nBO@example.net\nann@example.org' });
    expect((field('Approved addresses') as any).value).toBe('ann@example.org\nbo@example.net');
    await type('Reply-To', 'Desk@Example.com');
    await send(field('Reply-To'), 'void-change', { value: 'Desk@Example.com' });
    expect((field('Reply-To') as any).value).toBe('desk@example.com');
    await type('Hourly limit', '20');
    expect(blocked()).toBe(false);
    await submit();
    expect(sent('POST', RULES)[0]!.body).toEqual({
      agent_id: 'agt_helper',
      sender_identity_id: 'snd_helper',
      reply_to_address: 'desk@example.com',
      recipients: { mode: 'AGENT_SEND_RECIPIENT_MODE_ALLOWLIST', allowed_addresses: ['ann@example.org', 'bo@example.net'] },
      limits: { mode: 'AGENT_SEND_LIMIT_MODE_LIMITED', hourly_recipient_limit: '20' },
    });
    expect(el.querySelector('void-dialog')).toBeNull();
  });

  it('offers the senders of every page', async () => {
    const [sender] = fixture('senders').sender_identities;
    const page = (n: number) => ({ sender_identities: [{ ...sender, id: `snd_${n}`, mailbox_id: 'mbx_helper', address: `helper-${n}@example.com`, verified: true, enabled: true }] });
    let rules: object[] = [];
    answer({
      ...made,
      'GET /sender-identities': (c: Call) => {
        const token = new URLSearchParams(c.path.split('?')[1]).get('page_token');
        return token === 'p3' ? page(3) : token === 'p2' ? { ...page(2), next_page_token: 'p3' } : { ...page(1), next_page_token: 'p2' };
      },
      [`GET ${RULES}`]: () => ({ authorizations: rules }),
    });
    await show();
    await press('Allow agent sending');
    expect([...(field('Sender') as HTMLSelectElement).options].map((o) => o.textContent)).toEqual(expect.arrayContaining(['helper-1@example.com', 'helper-2@example.com', 'helper-3@example.com']));
    await pick('Sender', 'helper-3@example.com');
    await pick('Recipients', 'Any recipient');
    await pick('Sending limits', 'No Uplink limit');
    rules = [rule({ sender_identity_id: 'snd_3' })];
    await submit();
    expect(sent('POST', RULES)[0]!.body).toMatchObject({ sender_identity_id: 'snd_3', reply_to_address: 'helper-3@example.com' });
    expect(el.querySelector('tbody td')!.textContent).toBe('helper-3@example.com');
  });

  it.each([
    ['repeat', () => 'again', 2],
    ['never end', (n: number) => `p${n}`, 100],
  ])('stops when the pages of senders %s', async (_, next, asked) => {
    let n = 0;
    answer({ 'GET /sender-identities': () => ({ next_page_token: next(++n) }) });
    await show();
    const pages = sent('GET', '/sender-identities').filter((c) => c.path.includes('mailbox_id=mbx_helper'));
    expect(pages).toHaveLength(asked);
    expect(text()).toContain('Unable to load right now. Try again.');
  });

  it('asks for no more senders once the page is left', async () => {
    let first: (body: unknown) => void = () => {};
    answer({ 'GET /sender-identities': (c: Call) => (c.path.includes('mailbox_id=mbx_helper') ? new Promise((done) => (first = done)) : {}) });
    await show();
    unmount(el);
    const before = calls.length;
    first({ next_page_token: 'p2' });
    await settle();
    expect(calls).toHaveLength(before);
  });

  it('allows any recipient without limits, with advice and nothing in the way', async () => {
    answer(made);
    await show();
    await press('Allow agent sending');
    await pick('Recipients', 'Any recipient');
    expect(dialog().textContent).toContain(ADVICE);
    expect(has('Approved addresses')).toBe(false);
    await pick('Sending limits', 'No Uplink limit');
    expect(has('Hourly limit')).toBe(false);
    expect(blocked()).toBe(false);
    await submit();
    expect(sent('POST', RULES)[0]!.body).toMatchObject({
      recipients: { mode: 'AGENT_SEND_RECIPIENT_MODE_ANY' },
      limits: { mode: 'AGENT_SEND_LIMIT_MODE_UNLIMITED' },
    });
    expect(sent('POST', RULES)[0]!.body.recipients).not.toHaveProperty('allowed_addresses');
    // And the same for a rule that is there.
    await press('helper@example.com');
    await pick('Recipients', 'Any recipient');
    await pick('Sending limits', 'No Uplink limit');
    await submit();
    expect(sent('PUT', `${RULES}/asa_now`)[0]!.body).toEqual({
      expected_revision: '3',
      reply_to_address: 'helper@example.com',
      recipients: { mode: 'AGENT_SEND_RECIPIENT_MODE_ANY' },
      limits: { mode: 'AGENT_SEND_LIMIT_MODE_UNLIMITED' },
    });
  });

  it.each(['0', '-5', '1.5', '1e3', 'ten', '9223372036854775808'])('takes no limit of %s', async (wrong) => {
    await show();
    await press('Allow agent sending');
    await pick('Recipients', 'Any recipient');
    await type('Daily limit', '5');
    expect(blocked()).toBe(false);
    await type('Hourly limit', wrong);
    expect(blocked()).toBe(true);
    await submit();
    expect(sent('POST', RULES)).toHaveLength(0);
  });

  describe('of a rule with limits', () => {
    const edit = async () => {
      answer(made);
      await show();
      await press('helper@example.com');
    };
    const clear = (label: string) => send(el.querySelector(`void-button[aria-label="Clear limit: ${label}"]`)!, 'void-click');
    const put = () => sent('PUT', `${RULES}/asa_now`)[0]!.body;
    const LIMITED = { mode: 'AGENT_SEND_LIMIT_MODE_LIMITED' };

    it('keeps those that did not change', async () => {
      await edit();
      await type('Daily limit', '80');
      await submit();
      expect(put()).toEqual({
        expected_revision: '3',
        reply_to_address: 'helper@example.com',
        recipients: { mode: 'AGENT_SEND_RECIPIENT_MODE_ALLOWLIST', allowed_addresses: ['ann@example.org', 'bo@example.net'] },
        limits: { ...LIMITED, daily_recipient_limit: '80' },
      });
    });

    it('says which one is removed, and adds another', async () => {
      await edit();
      expect(el.querySelector('void-button[aria-label="Clear limit: Max per message"]')).toBeNull(); // there is none
      await clear('Hourly limit');
      await type('Max per message', '4');
      await submit();
      expect(put()).toMatchObject({ limits: { ...LIMITED, max_recipients_per_message: 4 }, clear_hourly_recipient_limit: true });
      expect(put().limits).not.toHaveProperty('hourly_recipient_limit');
      expect(put()).not.toHaveProperty('clear_daily_recipient_limit');
      expect(put()).not.toHaveProperty('clear_max_recipients_per_message');
    });

    it('removes none because its field is empty', async () => {
      await edit();
      await type('Hourly limit', '');
      expect((field('Hourly limit') as any).required).toBe(true); // the browser asks for it
      await submit();
      expect(put()).not.toHaveProperty('clear_hourly_recipient_limit');
      expect(put().limits).toEqual(LIMITED);
    });

    it('sets one again after all', async () => {
      await edit();
      await clear('Hourly limit');
      await type('Hourly limit', '7');
      await submit();
      expect(put().limits).toEqual({ ...LIMITED, hourly_recipient_limit: '7' });
      expect(put()).not.toHaveProperty('clear_hourly_recipient_limit');
    });

    it('needs one that is left', async () => {
      await edit();
      await clear('Hourly limit');
      await clear('Daily limit');
      expect(blocked()).toBe(true);
    });
  });

  it('shows what was sent under a rule, and who ended one', async () => {
    answer({ [`GET ${RULES}/asa_old/usage`]: { authorization_id: 'asa_old', hourly_used: '0', daily_used: '7' } });
    await show();
    const names = buttons('helper@example.com');
    await send(names[0]!, 'void-click');
    expect(dialog().textContent).toContain('Sent this hour3 / 10');
    expect(dialog().textContent).toContain('Sent today12 / 50');
    await press('Cancel');
    await send(buttons('helper@example.com')[1]!, 'void-click');
    expect(dialog().textContent).toContain('Revoked bybo');
    expect(dialog().textContent).toContain('Sent this hour0');
    expect(buttons('Save rule')).toHaveLength(0);
    expect(buttons('Revoke rule', dialog())).toHaveLength(0);
  });

  it('is revoked after a question', async () => {
    let ended = false;
    answer({
      [`POST ${RULES}/asa_now/revoke`]: () => ((ended = true), rule({ state: 'AGENT_SEND_AUTHORIZATION_STATE_REVOKED', revision: '4' })),
      [`GET ${RULES}`]: () => (ended ? {} : fixture('send-authorizations')),
    });
    await show();
    await press('Revoke rule');
    expect(dialog().querySelector('void-dialog-title')!.textContent).toBe('Revoke agent sending');
    expect(dialog().textContent).toContain('This agent will return to drafts only, and queued messages under this rule will not send.');
    expect(buttons('Revoke')).toHaveLength(1);
    expect(ended).toBe(false);
    await submit();
    expect(sent('POST', /revoke/).map((c) => c.body)).toEqual([{ expected_revision: '3' }]);
    expect(el.querySelector('void-dialog')).toBeNull();
    expect(text()).toContain('No agent sending rules yet.');
  });

  it('is revoked also when somebody changed the rule meanwhile', async () => {
    answer({
      [`POST ${RULES}/asa_now/revoke`]: (c: Call) => (c.body.expected_revision === '5' ? rule({ revision: '6' }) : problem(409, 'revision_conflict')),
      [`GET ${RULES}/asa_now`]: rule({ revision: '5' }),
    });
    await show();
    await press('Revoke rule');
    await submit();
    expect(sent('POST', /revoke/).map((c) => c.body.expected_revision)).toEqual(['3', '5']);
    expect(el.querySelector('void-dialog')).toBeNull();
  });

  it('is never shown as approved by a person', async () => {
    await open(`${HELPER}/sent`);
    const rows = [...el.querySelectorAll('.up-mail')].map((r) => [...r.querySelectorAll('void-state, void-badge')].map((b) => b.textContent));
    expect(rows).toEqual([
      ['Sent under agent rule', 'Delivered'],
      ['Sent under agent rule', 'Rule changed or revoked', 'Canceled before send'],
      ['Approved by human', 'Delivered'],
    ]);
  });

  it.each([
    ['a rule, whatever else is said', { agent_authorization: { authorization_id: 'asa_now', authorized_by: { kind: 'user', subject: 'ann' } }, approved_by: { kind: 'user', subject: 'ann' } }, ['Sent under agent rule']],
    ['an approval that is not of a person', { approved_by: { kind: 'agent', id: 'agt_helper' } }, []],
    ['neither', {}, []],
  ])('tells a sent message by %s', async (_, more, badges) => {
    answer({
      [`GET ${BOX}/deliveries/dlv_order`]: { ...fixture('delivery'), direction: 'MAIL_DIRECTION_OUTBOUND', submission_id: 'sub_1' },
      [`GET ${BOX}/submissions/sub_1`]: { ...fixture('submissions').submissions[0], ...more },
    });
    await open(`${BOX}/sent/dlv_order`);
    expect([...el.querySelectorAll('void-badge')].map((b) => b.textContent).filter((b) => /rule|human/.test(b!))).toEqual(badges);
  });
});

describe('inbox import', () => {
  const IMPORT = '/providers/con_inbox/inbox-import';
  const NOTE = 'All mail in this inbox goes to the selected mailbox. Anyone who can read that mailbox can see it.';
  const binding = (more: object = {}) => ({ ...fixture('inbox-import').binding, ...more });
  const choose = async (label: string, value: string) => {
    const select = field(label) as HTMLSelectElement;
    select.value = value;
    select.dispatchEvent(new Event('change', { bubbles: true }));
    await settle();
  };
  const start = () => dialog().querySelector('void-button[type="submit"]') as any;
  const dialogOf = async () => {
    await open('/settings');
    await press('Inbox import');
  };
  it('is there only for IMAP and POP3, and says where mail goes', async () => {
    await open('/settings');
    const rows = [...el.querySelectorAll('tbody tr')].map((r) => r.textContent!);
    expect(rows[0]).not.toContain('Inbox import');
    expect(rows[1]).toContain('Importing into Support');
    expect(buttons('Inbox import')).toHaveLength(1);
    expect(new Set(sent('GET', /inbox-import/).map((c) => c.path))).toEqual(new Set([IMPORT]));
  });

  it('is not said to be active once it has ended', async () => {
    answer({ [`GET ${IMPORT}`]: { binding: binding({ state: 'INBOX_IMPORT_STATE_REVOKED' }) } });
    await dialogOf();
    expect(text()).not.toContain('Importing into');
    expect(buttons('Stop import')).toHaveLength(0);
  });

  it('inbox import starts in one step without preview or consent checkbox', async () => {
    let started = false;
    answer({
      [`GET ${IMPORT}`]: () => (started ? fixture('inbox-import') : {}),
      [`PUT ${IMPORT}`]: () => ((started = true), binding()),
    });
    await dialogOf();
    expect(start().textContent).toBe('Start import');
    expect(start().disabled).toBe(true); // no mailbox yet
    await choose('Destination mailbox', 'mbx_support');
    expect(start().disabled).toBe(false);
    expect(dialog().textContent).toContain(NOTE);
    expect(dialog().querySelector('void-checkbox')).toBeNull();
    await submit();
    expect(sent('POST', /inbox-import/)).toHaveLength(0);
    expect(sent('PUT', IMPORT).map((c) => c.body)).toEqual([{ mailbox_id: 'mbx_support', import_mode: 'INBOX_IMPORT_MODE_NEW_ONLY' }]);
    expect(el.querySelector('void-dialog')).toBeNull();
    expect(text()).toContain('Importing into Support');
  });

  it('is replaced the same way, in the mode that was chosen', async () => {
    answer({ [`GET ${IMPORT}`]: fixture('inbox-import'), [`PUT ${IMPORT}`]: binding({ revision: '4' }) });
    await dialogOf();
    await choose('Destination mailbox', 'mbx_support');
    await choose('Messages to import', '2');
    await submit();
    expect(sent('PUT', IMPORT).map((c) => c.body)).toEqual([{ mailbox_id: 'mbx_support', import_mode: 'INBOX_IMPORT_MODE_INCLUDE_EXISTING' }]);
  });

  it('shows the account of the one that is active, without a folder for POP3', async () => {
    await dialogOf();
    expect(dialog().textContent).toContain('Source accountIMAP · imap.example.net:993 · team@example.net');
    expect(dialog().textContent).toContain('FolderINBOX');
    unmount(el);
    answer({ [`GET ${IMPORT}`]: { binding: binding({ source: { ...binding().source, protocol: 'INBOX_IMPORT_PROTOCOL_POP3', port: 995, folder: '' } }) } });
    await dialogOf();
    expect(dialog().textContent).toContain('POP3 · imap.example.net:995');
    expect(dialog().textContent).not.toContain('Folder');
  });

  it('stays open with the reason when it is refused', async () => {
    answer({ [`GET ${IMPORT}`]: {}, [`PUT ${IMPORT}`]: problem(403, 'permission_denied') });
    await dialogOf();
    await choose('Destination mailbox', 'mbx_support');
    await submit();
    expect(dialog().textContent).toContain('You do not have access to this action.');
  });

  const stop = async () => {
    await press('Stop import', dialog());
    const [, question] = el.querySelectorAll('void-dialog');
    expect(question!.textContent).toContain('Stop importing mail from this account? Already imported messages stay in the mailbox.');
    return () => send(question!.querySelector('form')!, 'submit');
  };

  it.each([true, false])('is stopped after a question, with the connection on: %s', async (enabled) => {
    let ended = false;
    const list = fixture('providers');
    list.connections[1].enabled = enabled;
    answer({
      'GET /providers': list,
      [`GET ${IMPORT}`]: () => (ended ? { binding: binding({ state: 'INBOX_IMPORT_STATE_REVOKED' }) } : fixture('inbox-import')),
      [`POST ${IMPORT}/revoke`]: () => ((ended = true), binding({ state: 'INBOX_IMPORT_STATE_REVOKED' })),
    });
    await dialogOf();
    expect(dialog().textContent).toContain('Importing intoSupport');
    expect(dialog().textContent).toContain('Messages to importExisting and new messages');
    expect(dialog().textContent).toContain('Authorized byann');
    expect(buttons('Stop import')).toHaveLength(1);
    expect(dialog().querySelectorAll('select')).toHaveLength(enabled ? 2 : 0);
    expect(start() !== null).toBe(enabled);
    const confirm = await stop();
    expect(ended).toBe(false);
    await confirm();
    expect(sent('POST', `${IMPORT}/revoke`).map((c) => c.body)).toEqual([{ expected_revision: '3' }]);
    expect(el.querySelectorAll('void-dialog')).toHaveLength(1);
    expect(text()).not.toContain('Importing into');
    expect(buttons('Stop import')).toHaveLength(0);
  });

  it('is stopped also when somebody replaced it meanwhile', async () => {
    let revision = '3';
    answer({
      [`GET ${IMPORT}`]: () => ({ binding: binding({ revision }) }),
      [`POST ${IMPORT}/revoke`]: (c: Call) => (c.body.expected_revision === '5' ? binding({ revision: '6' }) : problem(409, 'revision_conflict')),
    });
    await dialogOf();
    const confirm = await stop();
    revision = '5';
    await confirm();
    expect(sent('POST', `${IMPORT}/revoke`).map((c) => c.body.expected_revision)).toEqual(['3', '5']);
    expect(el.querySelectorAll('void-dialog')).toHaveLength(1);
  });

  it('is told on the messages that it brought in, and only on those', async () => {
    await open(`${BOX}/inbox`);
    const rows = [...el.querySelectorAll('.up-mail')].map((r) => [...r.querySelectorAll('[role="img"], void-badge')].map((b) => b.getAttribute('aria-label') ?? b.textContent));
    expect(rows).toEqual([['Unread', 'Attachments 1', 'Starred'], ['Imported']]);
  });

  it.each([
    ['IMAP', { protocol: 'INBOX_IMPORT_PROTOCOL_IMAP', folder: 'INBOX' }, true],
    ['POP3', { protocol: 'INBOX_IMPORT_PROTOCOL_POP3' }, false],
  ])('is told in a message from %s', async (_, more, folder) => {
    const inbox_import = { binding_id: 'imp_team', connection_id: 'con_inbox', account_label: 'Team inbox', ...more };
    answer({ [`GET ${BOX}/deliveries/dlv_order`]: { ...fixture('delivery'), inbound_provenance: 'INBOUND_DELIVERY_PROVENANCE_INBOX_IMPORT', inbox_import } });
    await open(`${BOX}/inbox/dlv_order`);
    expect([...el.querySelectorAll('void-badge')].map((b) => b.textContent)).toContain('Imported');
    expect(text()).toContain('Imported fromTeam inbox');
    expect(text().includes('FolderINBOX')).toBe(folder);
    expect(text()).not.toContain('Sender checks');
  });

  it('is not told in a message with a verified envelope', async () => {
    await open(`${BOX}/inbox/dlv_order`);
    const message = el.querySelector('.up-sheet')!.textContent;
    expect(message).toContain('Sender checks');
    expect(message).not.toContain('Imported');
  });
});

it('keeps what it had when the service is away', async () => {
  online();
  await open();
  answer({ [`GET ${BOX}/deliveries`]: [503, { status: 503, code: 'unavailable' }] });
  Socket.all[0]!.onopen!();
  await settle();
  expect(text()).toContain('Unable to load right now. Try again.');
  expect(text()).toContain('Question about my order');
});
