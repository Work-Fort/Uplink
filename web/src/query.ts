// SPDX-License-Identifier: Apache-2.0
import { createEffect, createSignal, onCleanup } from 'solid-js';
import { APIError } from './client';

export interface Answer<T> {
  /** The last answer to the present question, also while it is asked again or can't be. */
  data: T | undefined;
  /** When `data` came, by this computer's clock. */
  at: number;
  /** Why the last attempt failed; undefined once one succeeds. */
  error: APIError | undefined;
  loading: boolean;
}

/**
 * Asks a question whenever its key changes, and again every `poll`
 * milliseconds while the page is visible. `poll` may depend on the last answer.
 *
 * An answer is kept when the service can't be reached, since it was true at
 * `at`. It is dropped when the service refuses, or when the question changes.
 */
export function createQuery<T>(key: () => string, ask: (key: string, signal: AbortSignal) => Promise<T>, poll: (last: T | undefined) => number = () => 0) {
  const [answer, setAnswer] = createSignal<Answer<T>>(
    { data: undefined, at: 0, error: undefined, loading: true },
    { ownedWrite: true },
  );
  let last: Answer<T> = { data: undefined, at: 0, error: undefined, loading: true };
  let current: string | undefined;
  let running: AbortController | undefined;
  let timer: ReturnType<typeof setTimeout> | undefined;

  const show = (next: Partial<Answer<T>>) => {
    last = { ...last, ...next };
    setAnswer(last);
  };

  async function load(): Promise<void> {
    if (current === undefined) return;
    clearTimeout(timer);
    running?.abort();
    const mine = (running = new AbortController());
    show({ loading: true });
    try {
      const data = await ask(current, mine.signal);
      if (mine.signal.aborted) return;
      show({ data, at: Date.now(), error: undefined, loading: false });
    } catch (err) {
      if (mine.signal.aborted) return;
      const error = err instanceof APIError ? err : new APIError(502, err instanceof Error ? err.message : String(err));
      show({ error, loading: false, ...(error.unreachable ? {} : { data: undefined }) });
    }
    const wait = poll(last.data);
    if (wait > 0) timer = setTimeout(tick, wait);
  }

  // A hidden page asks nothing; it asks at once when it is shown again.
  const tick = () => {
    if (document.visibilityState !== 'hidden') void load();
  };
  const shown = () => {
    const wait = poll(last.data);
    if (wait > 0 && document.visibilityState !== 'hidden' && Date.now() - last.at >= wait) void load();
  };
  document.addEventListener('visibilitychange', shown);

  createEffect(key, (next) => {
    if (next !== current) {
      current = next;
      show({ data: undefined, at: 0, error: undefined });
    }
    void load();
  });
  onCleanup(() => {
    running?.abort();
    clearTimeout(timer);
    document.removeEventListener('visibilitychange', shown);
  });
  return { answer, reload: () => void load() };
}
