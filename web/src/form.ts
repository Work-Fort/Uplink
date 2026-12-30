// SPDX-License-Identifier: Apache-2.0
// What the forms of the settings share.
import { createSignal } from 'solid-js';
import type { Option } from './ui';

/** Enough for all connections and domains of a Fort, which don't grow with its people. */
export const MANY = 100;

/** The form's values, each under its name in the contract. */
export function createForm<T extends object>(start: T) {
  const [values, setValues] = createSignal<{ of: T }>({ of: start }, { ownedWrite: true });
  let now = start;
  return {
    values: () => values().of,
    now: () => now,
    set: <K extends keyof T>(name: K) => (value: T[K]) => {
      now = { ...now, [name]: value };
      setValues({ of: now });
    },
  };
}

export const cap = (text: string): bigint | undefined => (/^\d+$/.test(text.trim()) ? BigInt(text.trim()) : undefined);
export const shown = (n: bigint | number | undefined): string => (n === undefined ? '' : String(n));
export const enumOptions = (names: Partial<Record<number, string>>): Option[] =>
  Object.entries(names).map(([value, label]) => ({ value, label: label! }));
