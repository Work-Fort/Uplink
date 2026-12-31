// SPDX-License-Identifier: Apache-2.0
// The address of what is shown: the view, the mailbox and what is open in it.

export const VIEWS = ['inbox', 'sent', 'drafts', 'review', 'archive', 'trash', 'quarantine', 'settings'] as const;
export type View = (typeof VIEWS)[number];

export const TABS = ['providers', 'domains', 'senders', 'mailboxes', 'suppressions', 'sending'] as const;
export type Tab = (typeof TABS)[number];

/** How many tabs of the settings are in a row. The others are in the menu at its end: their long names have to fit on a phone. */
export const TABS_IN_ROW = 2;

export interface Place {
  view: View;
  /** "" until one is chosen. Quarantine and settings have none. */
  mailbox: string;
  /** A delivery, a quarantined message, or a draft. "new" is a draft that isn't saved yet. */
  item: string;
  /** The delivery that a new draft answers. */
  reply: string;
  tab: Tab | '';
}

export const NEW = 'new';

export function place(view: View, more: Partial<Place> = {}): Place {
  return { view, mailbox: '', item: '', reply: '', tab: '', ...more };
}

/** Whatever isn't an address of the UI shows its start. */
export function parsePlace(route: string | undefined): Place {
  try {
    const url = new URL(route || '/', 'http://ui');
    const found = /^(?:\/forts\/[^/]+)?\/uplink(?:\/mailboxes\/([^/]+))?\/([a-z]+)(?:\/([^/]+))?\/?$/.exec(url.pathname);
    const view = VIEWS.find((v) => v === found?.[2]);
    if (!found || !view) return place('inbox');
    const fortWide = view === 'quarantine' || view === 'settings';
    const mailbox = fortWide ? '' : decodeURIComponent(found[1] ?? '');
    const item = mailbox || view === 'quarantine' ? decodeURIComponent(found[3] ?? '') : '';
    return place(view, {
      mailbox,
      item,
      reply: view === 'drafts' && item === NEW ? (url.searchParams.get('reply') ?? '') : '',
      tab: view === 'settings' ? (TABS.find((t) => t === url.searchParams.get('tab')) ?? '') : '',
    });
  } catch {
    return place('inbox');
  }
}

export function placeHref(fort: string | undefined, p: Place): string {
  let path = `${fort ? `/forts/${encodeURIComponent(fort)}` : ''}/uplink`;
  if (p.mailbox) path += `/mailboxes/${encodeURIComponent(p.mailbox)}`;
  path += `/${p.view}`;
  if ((p.mailbox || p.view === 'quarantine') && p.item) path += `/${encodeURIComponent(p.item)}`;
  if (p.reply) return `${path}?reply=${encodeURIComponent(p.reply)}`;
  return p.tab ? `${path}?tab=${p.tab}` : path;
}
