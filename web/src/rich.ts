// SPDX-License-Identifier: Apache-2.0
// Formatted text of drafts. Its HTML may be from an agent, so the page never parses it:
// it is read here into a few known elements, and those are made one by one.
import { validLink } from './body';

export type Rich = string | { tag: string; href?: string; of: Rich[] };

const BLOCKS = new Set(['p', 'div', 'ul', 'ol', 'li', 'blockquote', 'pre', 'h1', 'h2', 'h3']);
/** What Uplink keeps, too. */
const KNOWN = new Set([...BLOCKS, 'br', 'strong', 'b', 'em', 'i', 'u', 'code', 'a']);
/** Those that plain text has as well: its lines. */
const PLAIN = new Set(['div', 'p', 'br']);

const isBlock = (n: Rich | undefined): boolean => typeof n === 'object' && BLOCKS.has(n.tag);

const NAMED: Record<string, string> = { amp: '&', lt: '<', gt: '>', quot: '"', apos: "'", nbsp: '\u00a0' };
const decode = (s: string): string =>
  s.replace(/&(?:#(\d{1,7})|#x([0-9a-f]{1,6})|([a-z]+));/gi, (all, dec?: string, hex?: string, name?: string) => {
    if (name) return NAMED[name] ?? all;
    const code = dec ? Number(dec) : parseInt(hex!, 16);
    return code > 0 && code <= 0x10ffff ? String.fromCodePoint(code) : all;
  });
const encode = (s: string): string => s.replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');

/** Reads the HTML of a draft as Uplink writes it. A tag with anything else in it does nothing. */
export function readHTML(html: string): Rich[] {
  const root: { tag: string; of: Rich[] } = { tag: '', of: [] };
  const open = [root];
  for (const [token, end, name, href] of html.matchAll(/<(\/?)([a-z][a-z0-9]*)(?:\s+href="([^"]*)")?[^<>]*>|[^<]+|</gi)) {
    const at = open[open.length - 1]!;
    const tag = name?.toLowerCase();
    if (!tag) {
      let text = decode(token);
      if (!open.some((n) => n.tag === 'pre')) {
        text = text.replace(/[ \t\r\n]+/g, ' ');
        const before = at.of[at.of.length - 1];
        // Between blocks it is only the layout of the source.
        if (text === ' ' && (isBlock(before) || (!before && (at === root || BLOCKS.has(at.tag))))) continue;
      }
      at.of.push(text);
    } else if (!KNOWN.has(tag)) {
      continue;
    } else if (end) {
      const from = open.findLastIndex((n) => n.tag === tag);
      if (from > 0) open.length = from;
    } else {
      const node: Exclude<Rich, string> = { tag, of: [] };
      if (tag === 'a') {
        const to = decode(href ?? '');
        if (!validLink(to)) continue;
        node.href = to;
      }
      at.of.push(node);
      if (tag !== 'br') open.push(node);
    }
  }
  return root.of;
}

/** Plain text, with a block for each line. */
export const readText = (text: string): Rich[] =>
  text.split(/\r?\n/).map((line) => ({ tag: 'div', of: line ? [line] : [{ tag: 'br', of: [] }] }));

/** What is in an editor. Whatever a browser puts there besides the known elements is left out. */
export function readNodes(from: Node, pre = false): Rich[] {
  return [...from.childNodes].flatMap((n): Rich[] => {
    if (n.nodeType === Node.TEXT_NODE) {
      const text = n.textContent!;
      return pre ? [text] : text.split('\n').flatMap((line, i): Rich[] => [...(i > 0 ? [{ tag: 'br', of: [] }] : []), ...(line ? [line] : [])]);
    }
    if (!(n instanceof HTMLElement)) return [];
    const tag = n.localName;
    const of = readNodes(n, pre || tag === 'pre');
    if (!KNOWN.has(tag)) return of;
    if (tag !== 'a') return [{ tag, of }];
    const href = n.getAttribute('href') ?? '';
    return validLink(href) ? [{ tag, href, of }] : of;
  });
}

/** Whether it has more than plain text can say. */
export const formatted = (nodes: readonly Rich[]): boolean => nodes.some((n) => typeof n === 'object' && (!PLAIN.has(n.tag) || formatted(n.of)));

export function writeHTML(nodes: readonly Rich[], pre = false): string {
  return nodes
    .map((n, i) => {
      if (typeof n === 'string') {
        if (pre) return encode(n);
        // Else spaces next to each other, or at the start of a line, are lost.
        const text = n.replace(/ {2,}/g, (s) => '\u00a0'.repeat(s.length - 1) + ' ');
        return encode(i === 0 ? text.replace(/^ /, '\u00a0') : text);
      }
      if (n.tag === 'br') return '<br>';
      return `<${n.tag}${n.href ? ` href="${encode(n.href)}"` : ''}>${writeHTML(n.of, pre || n.tag === 'pre')}</${n.tag}>`;
    })
    .join('');
}

interface Lines {
  text: string;
  /** Has an empty line around it. */
  apart: boolean;
}

const words = (nodes: readonly Rich[]): string =>
  nodes.reduce<string>((before, n) => {
    if (typeof n === 'string') return before + n;
    if (n.tag === 'br') return `${before}\n`;
    const text = words(n.of);
    if (n.href && n.href !== text.trim() && n.href !== `mailto:${text.trim()}`) return `${before}${text} (${n.href})`;
    return isBlock(n) && before ? `${before}\n${text}` : before + text;
  }, '');

const join = (all: readonly Lines[]): string =>
  all.reduce((before, l, i) => (i === 0 ? l.text : `${before}${l.apart || all[i - 1]!.apart ? '\n\n' : '\n'}${l.text}`), '');
const indent = (text: string, first: string, rest: string): string => first + text.replace(/\n/g, `\n${rest}`);

function lines(nodes: readonly Rich[]): Lines[] {
  const out: Lines[] = [];
  let line: Rich[] = [];
  const flush = () => {
    // The last break of a line only ends it.
    if (line.length > 0) out.push({ text: words(line).replace(/\n$/, ''), apart: false });
    line = [];
  };
  for (const n of nodes) {
    if (typeof n === 'string' || !isBlock(n)) {
      line.push(n);
      continue;
    }
    flush();
    const inside = lines(n.of);
    if (n.tag === 'div') out.push(...(inside.length > 0 ? inside : [{ text: '', apart: false }]));
    else if (n.tag === 'ul' || n.tag === 'ol') {
      let count = 0;
      const items = n.of.filter(isBlock).map((item) => {
        const { tag, of } = item as Exclude<Rich, string>;
        if (tag !== 'li') return indent(join(lines([item])), '  ', '  '); // browsers put a list right into another
        const mark = n.tag === 'ol' ? `${++count}. ` : '- ';
        return indent(join(lines(of)), mark, ' '.repeat(mark.length));
      });
      out.push({ text: items.join('\n'), apart: false });
    } else if (n.tag === 'blockquote') out.push({ text: indent(join(inside), '> ', '> '), apart: false });
    else out.push({ text: join(inside), apart: n.tag !== 'li' });
  }
  flush();
  return out;
}

/** The same as plain text, for those who read no HTML. */
export const writeText = (nodes: readonly Rich[]): string => join(lines(nodes)).replace(/\u00a0/g, ' ');

/** Makes the elements. For a reader, links open outside and say where they go. */
export function make(nodes: readonly Rich[], reading = false): DocumentFragment {
  const out = document.createDocumentFragment();
  for (const n of nodes) {
    if (typeof n === 'string') {
      out.append(n);
      continue;
    }
    const el = document.createElement(n.tag);
    el.append(make(n.of, reading));
    out.append(el);
    if (!n.href) continue;
    el.setAttribute('href', n.href);
    if (!reading) continue;
    el.setAttribute('target', '_blank');
    el.setAttribute('rel', 'noopener noreferrer');
    if (el.textContent!.trim() !== n.href) out.append(` (${n.href})`);
  }
  return out;
}

/** What an editor starts with: every line is in a block, as browsers continue them. */
export function editable(html: string, text: string): Rich[] {
  if (!html) return readText(text);
  const out: Rich[] = [];
  let line: Rich[] = [];
  const flush = () => {
    if (line.length > 0) out.push({ tag: 'div', of: line });
    line = [];
  };
  for (const n of readHTML(html)) {
    if (isBlock(n)) {
      flush();
      out.push(n);
    } else line.push(n);
  }
  flush();
  return out;
}

/** Whether the plain text has a word that the formatted one doesn't: a reviewer has to see both then. */
export function saysMore(text: string, html: string): boolean {
  const all = (s: string) => s.toLowerCase().match(/[\p{L}\p{N}]+/gu) ?? [];
  const shown = new Set(all(writeText(readHTML(html))));
  return all(text).some((word) => !shown.has(word));
}

/** The address that somebody typed for a link, or '' when it can't be one. */
export function linkTo(typed: string): string {
  const s = typed.trim();
  const full = /^[a-z][a-z0-9+.-]*:(?!\d)/i.test(s) ? s : /^[^\s@/]+@[^\s@/]+\.[^\s@/]+$/.test(s) ? `mailto:${s}` : /^[^\s/]+\.[^\s/]+/.test(s) ? `https://${s}` : '';
  const known = full.replace(/^(https?|mailto):/i, (scheme) => scheme.toLowerCase());
  return validLink(known) ? known : '';
}
