// SPDX-License-Identifier: Apache-2.0
import type { JSX } from '@solidjs/web';
import { createContext, useContext } from 'solid-js';
import type { Client } from './client';
import type { Live } from './live';
import type { Place } from './route';

/** What every view works with. */
export interface Desk {
  client: Client;
  live: Live;
  go(place: Place): void;
  href(place: Place): string;
  toast(text: string): void;
}

export const DeskContext = createContext<Desk>();

export const useDesk = (): Desk => useContext(DeskContext);

/** A link in the UI: a real address, so that it opens in a new tab too. */
export function Link(props: { to: Place; current?: boolean; children: JSX.Element }) {
  const desk = useDesk();
  return (
    <a
      href={desk.href(props.to)}
      aria-current={props.current ? 'page' : undefined}
      onClick={(e: MouseEvent) => {
        if (e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
        e.preventDefault();
        desk.go(props.to);
      }}
    >
      {props.children}
    </a>
  );
}
