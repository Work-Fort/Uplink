// SPDX-License-Identifier: Apache-2.0
import type { JSX } from '@solidjs/web';
import { createContext, useContext } from 'solid-js';
import type { Client } from './client';
import type { Senders } from './drafts';
import type { Live } from './live';
import type { createFolds } from './priority';
import type { Place } from './route';

/** What every view works with. */
export interface Desk {
  client: Client;
  live: Live;
  folds: ReturnType<typeof createFolds>;
  go(place: Place): void;
  href(place: Place): string;
  toast(text: string): void;
  /** Leaves what is open, for the list that it lies over. */
  close(): void;
  /** Tells the lists that something in them was changed here. */
  changed(): void;
  onChanged(listener: () => void): () => void;
  /** Who the mailbox that is open can send as. */
  senders: Senders;
  /** Whether there is room for one column only. */
  phone(): boolean;
  /** Opens the navigation, where it isn't there all the time. */
  menu(): void;
  /** Whether this is the message or draft that is open. */
  isOpen(view: Place['view'], item: string): boolean;
}

export const DeskContext = createContext<Desk>();

export const useDesk = (): Desk => useContext(DeskContext);

/** A link in the UI: a real address, so that it opens in a new tab too. */
export function Link(props: { to: Place; current?: boolean | 'true'; class?: string; title?: string; children: JSX.Element }) {
  const desk = useDesk();
  return (
    <a
      href={desk.href(props.to)}
      class={props.class}
      title={props.title}
      aria-current={props.current === 'true' ? 'true' : props.current ? 'page' : undefined}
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
