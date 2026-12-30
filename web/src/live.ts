// SPDX-License-Identifier: Apache-2.0
// The change events of one mailbox. They say only that something changed: whoever
// shows it asks for it again.
import { createSignal } from 'solid-js';
import { fromWireJson, MailboxEventSchema, type MailboxEvent, type MailboxEventKind } from '@workfort/proto';
import { APIError, type Client } from './client';

/** Events are asked for in pages of this size after a lost connection. */
const PAGE = 200;
const FIRST_WAIT = 1_000;
const LONGEST_WAIT = 30_000;

/** What happened: one event, or undefined when anything may have changed. */
type Listener = (event: MailboxEvent | undefined) => void;

export type Live = ReturnType<typeof createLive>;

export function createLive(client: Client) {
  const [lost, setLost] = createSignal(false, { ownedWrite: true });
  const listeners = new Set<Listener>();
  let mailbox = '';
  let stop = () => {};

  const tell = (event: MailboxEvent | undefined) => {
    for (const listener of [...listeners]) listener(event);
  };

  function run(of: string): () => void {
    const ended = new AbortController();
    let cursor = '';
    let failures = 0;
    let opened = false;
    let socket: WebSocket | undefined;
    let timer: ReturnType<typeof setTimeout> | undefined;

    const emit = (event: MailboxEvent) => {
      cursor = event.eventId;
      tell(event);
    };
    const retry = () => {
      if (ended.signal.aborted) return;
      setLost(true);
      const wait = Math.min(LONGEST_WAIT, FIRST_WAIT * 2 ** failures++);
      timer = setTimeout(() => void again(), wait * (0.75 + Math.random() / 2));
    };

    /**
     * Reads what was missed, then connects. A browser doesn't say why a WebSocket was
     * refused, so this asks first: the cursor can be too old, or the mailbox closed to us.
     */
    async function again() {
      try {
        if (!cursor) await client.events(of, '', 1, ended.signal); // only for the refusal
        for (let more = cursor !== ''; more; ) {
          const answer = await client.events(of, cursor, PAGE, ended.signal);
          if (ended.signal.aborted) return;
          answer.events.forEach(emit);
          more = answer.events.length > 0 && answer.nextCursor !== '';
          if (answer.nextCursor) cursor = answer.nextCursor;
        }
      } catch (err) {
        if (ended.signal.aborted) return;
        const status = err instanceof APIError ? err.status : 0;
        if (status === 403 || status === 404) {
          setLost(false);
          if (opened) tell(undefined); // the views find out by themselves
          return;
        }
        if (status !== 410 && status !== 400) return retry();
        cursor = ''; // connect without one; then everything is read again
      }
      if (!ended.signal.aborted) connect();
    }

    function connect() {
      const url = new URL(`${client.base}/events/stream`, window.location.href);
      url.protocol = url.protocol === 'https:' ? 'wss:' : 'ws:';
      url.searchParams.set('mailbox_id', of);
      if (cursor) url.searchParams.set('after_cursor', cursor);
      const mine = (socket = new WebSocket(url));
      const blind = cursor === '';
      mine.onopen = () => {
        if (ended.signal.aborted) return;
        failures = 0;
        opened = true;
        setLost(false);
        // Without a cursor, whatever changed before now isn't told.
        if (blind) tell(undefined);
      };
      mine.onmessage = (message) => {
        if (ended.signal.aborted) return;
        try {
          emit(fromWireJson(MailboxEventSchema, JSON.parse(String(message.data)) as never));
        } catch {
          mine.close(); // not from Uplink: read again instead
        }
      };
      mine.onclose = retry;
    }

    void again();
    return () => {
      ended.abort();
      clearTimeout(timer);
      if (socket) {
        socket.onopen = socket.onmessage = socket.onclose = null;
        socket.close();
      }
    };
  }

  return {
    /** The connection was lost, so what is shown may be old. */
    lost,
    /** Follows this mailbox instead of the one before; "" follows none. */
    follow(next: string) {
      if (next === mailbox) return;
      stop();
      mailbox = next;
      setLost(false);
      stop = next ? run(next) : () => {};
    },
    /** Calls the listener for events of these kinds, and when anything may have changed. */
    on(kinds: readonly MailboxEventKind[], listener: Listener): () => void {
      const mine: Listener = (event) => {
        if (!event || kinds.includes(event.kind)) listener(event);
      };
      listeners.add(mine);
      return () => listeners.delete(mine);
    },
  };
}
