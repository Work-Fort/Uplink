// SPDX-License-Identifier: Apache-2.0
import type { Timestamp } from '@bufbuild/protobuf/wkt';
import { timestampDate } from '@bufbuild/protobuf/wkt';
import type { ActorRef, EmailAddress } from '@workfort/proto';
import { NONE } from './copy';

export function when(t: Timestamp | undefined): string {
  return t ? timestampDate(t).toLocaleString(undefined, { dateStyle: 'medium', timeStyle: 'short' }) : NONE;
}

const UNITS = ['byte', 'kilobyte', 'megabyte', 'gigabyte'] as const;

export function size(bytes: bigint): string {
  let n = Number(bytes);
  let unit = 0;
  while (n >= 1000 && unit < UNITS.length - 1) {
    n /= 1000;
    unit++;
  }
  return new Intl.NumberFormat(undefined, { style: 'unit', unit: UNITS[unit], unitDisplay: 'short', maximumFractionDigits: 1 }).format(n);
}

/** Without the characters that make text run backwards over what is next to it. */
export const inLine = (text: string): string => text.replace(/[\u202a-\u202e\u2066-\u2069]/g, '');

/** Who did something. The service has no more than an ID for most. */
export const showActor = (a: ActorRef | undefined): string => inLine(a?.username || a?.subject || a?.id || '') || NONE;

type Address = Pick<EmailAddress, 'address' | 'displayName'>;

/** The address is always there: the name is only what the sender claims. */
export function showAddress(a: Address | undefined): string {
  const name = inLine(a?.displayName ?? '');
  if (!a?.address) return name || NONE;
  if (!name) return a.address;
  const plain = /^[^",;<>\\]*$/.test(name);
  return `${plain ? name : `"${name.replace(/["\\]/g, '\\$&')}"`} <${a.address}>`;
}

export const showAddresses = (list: readonly Address[]): string => list.map(showAddress).join(', ');

/**
 * Reads what `showAddresses` writes: addresses, with or without a name, between
 * commas, semicolons or line breaks. The service says which aren't valid.
 */
export function readAddresses(text: string): Address[] {
  const parts: string[] = [];
  let part = '';
  let quoted = false;
  for (let i = 0; i < text.length; i++) {
    const c = text[i]!;
    if (quoted && c === '\\' && i + 1 < text.length) part += c + text[++i]!;
    else if (!quoted && /[,;\n]/.test(c)) {
      parts.push(part);
      part = '';
    } else {
      if (c === '"') quoted = !quoted;
      part += c;
    }
  }
  parts.push(part);
  return parts
    .map((p) => p.trim())
    .filter(Boolean)
    .map((p) => {
      const named = /^(.*)<([^<>]*)>$/s.exec(p);
      if (!named) return { address: p, displayName: '' };
      const name = named[1]!.trim();
      const inner = /^"(.*)"$/s.exec(name);
      return { address: named[2]!.trim(), displayName: inner ? inner[1]!.replace(/\\(.)/gs, '$1') : name };
    });
}

export const readList = (text: string): string[] =>
  text
    .split(/[\s,;]+/)
    .filter(Boolean);

/**
 * Addresses as the service keeps them: lower case, each once. Only ASCII letters change,
 * so that one which merely looks like another isn't turned into it.
 */
export const canonical = (text: string): string => text.trim().replace(/[A-Z]/g, (c) => c.toLowerCase());
export const canonicalList = (text: string): string[] => [...new Set(readList(text).map(canonical))];
