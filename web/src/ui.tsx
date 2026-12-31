// SPDX-License-Identifier: Apache-2.0
// What the views share.
import type { JSX } from '@solidjs/web';
import { createMemo, createSignal, For, onCleanup, Show, untrack } from 'solid-js';
import type { MailboxEventKind } from '@workfort/proto';
import { APIError, type Page, type PageRequest } from './client';
import { COPY, FIELDS, NONE } from './copy';
import { on } from './events';
import { count } from './format';
import { Icon } from './icons';
import { useDesk } from './nav';
import { createQuery, type Answer } from './query';

export type Color = 'default' | 'error' | 'warning' | 'success' | 'info' | 'notice';

export function Button(props: {
  onPress: () => void;
  variant?: 'outline' | 'filled' | 'ghost';
  size?: 'sm' | 'md';
  color?: Color;
  /** For assistive technology, when the text alone doesn't say what it is about. */
  label?: string;
  disabled?: boolean;
  children: JSX.Element;
}) {
  return (
    <void-button
      variant={props.variant ?? 'outline'}
      size={props.size ?? 'md'}
      color={props.color ?? 'default'}
      aria-label={props.label}
      prop:disabled={props.disabled ?? false}
      ref={on('void-click', () => {
        if (!props.disabled) props.onPress();
      })}
    >
      {props.children}
    </void-button>
  );
}

export interface MenuItem {
  value: string;
  label: string;
  run: () => void;
  disabled?: boolean;
  /** Deletes something. It comes last, apart from the others. */
  destructive?: boolean;
}

/** What doesn't fit in a row of at most four controls. */
export function Menu(props: { label: string; items: readonly MenuItem[]; current?: string }) {
  // The trigger says which of them is shown, so that it isn't hidden in the menu.
  const current = () => props.items.find((i) => i.value === props.current)?.label;
  return (
    <Show when={props.items.length > 0}>
      <void-dropdown-menu>
        <void-dropdown-menu-trigger>
          <void-button variant={current() ? 'outline' : 'ghost'} aria-label={current() ? `${props.label}: ${current()}` : props.label}>
            {current()}
            <Icon name="more" />
          </void-button>
        </void-dropdown-menu-trigger>
        <void-dropdown-menu-content>
          <For each={props.items} keyed={(i: MenuItem) => i.value}>
            {(i, n) => (
              <>
                <Show when={i().destructive && n() > 0}>
                  <void-dropdown-menu-separator />
                </Show>
                <void-dropdown-menu-item
                  value={i().value}
                  prop:disabled={i().disabled ?? false}
                  prop:destructive={i().destructive ?? false}
                  aria-current={i().value === props.current ? 'page' : undefined}
                  ref={on('void-select', () => {
                    const item = untrack(i);
                    if (!item.disabled) item.run();
                  })}
                >
                  <Show when={i().value === props.current} fallback={i().label}>
                    <strong>{i().label}</strong>
                  </Show>
                </void-dropdown-menu-item>
              </>
            )}
          </For>
        </void-dropdown-menu-content>
      </void-dropdown-menu>
    </Show>
  );
}

export function Text(props: {
  label: string;
  value: string;
  onInput: (value: string) => void;
  /** Once the user is done with the field. */
  onChange?: (value: string) => void;
  helper?: string;
  placeholder?: string;
  type?: 'text' | 'number' | 'date';
  required?: boolean;
  disabled?: boolean;
}) {
  return (
    <void-field label={props.label} required={props.required}>
      <void-input
        type={props.type ?? 'text'}
        autocomplete="off"
        placeholder={props.placeholder}
        required={props.required}
        prop:disabled={props.disabled ?? false}
        prop:value={props.value}
        ref={(el: HTMLElement) => {
          on<{ value: string }>('void-input', (d) => props.onInput(d.value))(el);
          on<{ value: string }>('void-change', (d) => props.onChange?.(d.value))(el);
        }}
      />
      <Show when={props.helper}>
        <void-field-helper>{props.helper}</void-field-helper>
      </Show>
    </void-field>
  );
}

/** A field that filters a list on the server, once the typing stops. */
export function Search(props: { label: string; placeholder?: string; value: string; onSearch: (value: string) => void }) {
  let timer: ReturnType<typeof setTimeout> | undefined;
  onCleanup(() => clearTimeout(timer));
  return (
    <void-input
      type="search"
      autocomplete="off"
      aria-label={props.label}
      placeholder={props.placeholder}
      prop:value={props.value}
      ref={on<{ value: string }>('void-input', (d) => {
        clearTimeout(timer);
        timer = setTimeout(() => props.onSearch(d.value.trim()), 300);
      })}
    />
  );
}

export interface Option {
  value: string;
  label: string;
}

export function Choice(props: { label: string; value: string; options: readonly Option[]; onChange: (value: string) => void; disabled?: boolean }) {
  return (
    <void-field label={props.label}>
      <void-select>
        <select disabled={props.disabled} onChange={(e: Event) => props.onChange((e.currentTarget as HTMLSelectElement).value)}>
          <For each={props.options} keyed={(o: Option) => o.value}>
            {(o) => (
              <option value={o().value} selected={o().value === props.value}>
                {o().label}
              </option>
            )}
          </For>
        </select>
      </void-select>
    </void-field>
  );
}

/** A choice that filters the list below it. It is in one row with others, so its name isn't shown. */
export function Filter(props: { label: string; value: string; options: readonly Option[]; onChange: (value: string) => void }) {
  return (
    <void-select class="up-filter" aria-label={props.label}>
      <select onChange={(e: Event) => props.onChange((e.currentTarget as HTMLSelectElement).value)}>
        <For each={props.options}>
          {(o) => (
            <option value={o.value} selected={o.value === props.value}>
              {o.label}
            </option>
          )}
        </For>
      </select>
    </void-select>
  );
}

export function Switch(props: { label: string; checked: boolean; onChange: (checked: boolean) => void; disabled?: boolean }) {
  return (
    <void-switch
      prop:checked={props.checked}
      prop:disabled={props.disabled ?? false}
      ref={on<{ checked: boolean }>('void-change', (d) => props.onChange(d.checked))}
    >
      {props.label}
    </void-switch>
  );
}

/** What went wrong, for people. What a request got wrong, the service says itself. */
export function problem(err: unknown): string {
  if (!(err instanceof APIError) || err.unreachable || err.status === 404) return COPY.unavailable;
  if (err.status === 403) return COPY.denied;
  if (err.status === 429) return COPY.quota;
  if (!err.message) return COPY.unavailable;
  const field = FIELDS[err.field.replace(/^body\./, '').replace(/[.[].*$/, '')];
  return field ? `${field}: ${err.message}` : err.message;
}

export function Notice(props: { color: Color; children: JSX.Element; action?: JSX.Element }) {
  return (
    <void-alert color={props.color}>
      <void-alert-description>{props.children}</void-alert-description>
      <Show when={props.action}>
        <void-alert-actions>{props.action}</void-alert-actions>
      </Show>
    </void-alert>
  );
}

/** Why the last thing that was tried didn't work. */
export function Failure(props: { error: unknown }) {
  return (
    <Show when={props.error}>
      <Notice color="error">{problem(props.error)}</Notice>
    </Show>
  );
}

/** Why a question has no answer, or none that is new. */
export function Trouble(props: { answer: Answer<unknown>; reload: () => void }) {
  const error = () => props.answer.error;
  return (
    <Show when={error()}>
      <Notice
        color={error()?.status === 403 ? 'warning' : 'error'}
        action={
          <Show when={error()?.status !== 403}>
            <Button size="sm" onPress={props.reload}>
              {COPY.reload}
            </Button>
          </Show>
        }
      >
        {problem(error())}
      </Notice>
    </Show>
  );
}

export function Loading() {
  return (
    <>
      <void-skeleton aria-busy="true" />
      <void-skeleton />
      <void-skeleton />
    </>
  );
}

export function Empty(props: { children: string }) {
  return (
    <void-empty bordered size="sm">
      <h3>{props.children}</h3>
    </void-empty>
  );
}

/**
 * Runs what a button does, one at a time, and keeps the reason when it fails.
 * Nothing is shown any more once the view is gone.
 */
export function createAction() {
  const [busy, setBusy] = createSignal(false, { ownedWrite: true });
  const [error, setError] = createSignal<unknown>(undefined, { ownedWrite: true });
  let running = false;
  let gone = false;
  onCleanup(() => {
    gone = true;
  });
  return {
    busy,
    error,
    clear: () => setError(undefined),
    async run(what: () => Promise<unknown>): Promise<boolean> {
      if (running) return false;
      running = true;
      setBusy(true);
      setError(undefined);
      try {
        await what();
        return !gone;
      } catch (err) {
        if (!gone) setError(() => err);
        return false;
      } finally {
        running = false;
        if (!gone) setBusy(false);
      }
    },
  };
}

/** Asks again when the live events say that something of these kinds changed. */
export function useLive(kinds: readonly MailboxEventKind[], reload: () => void, about?: () => string | undefined): void {
  let timer: ReturnType<typeof setTimeout> | undefined;
  const off = useDesk().live.on(kinds, (event) => {
    if (event && about && event.resourceId !== about()) return;
    clearTimeout(timer);
    timer = setTimeout(reload, 200); // changes often come in groups
  });
  onCleanup(() => {
    off();
    clearTimeout(timer);
  });
}

/** Asks again after something was changed here, which the live events may not tell. */
export function useChanges(reload: () => void): void {
  onCleanup(useDesk().onChanged(reload));
}

/** One of a few, all of them in sight. */
export function Segments(props: { label: string; value: string; options: readonly Option[]; onChange: (value: string) => void }) {
  return (
    <void-segmented-control size="sm" class="up-filters" aria-label={props.label} prop:value={props.value} ref={on<{ value: string }>('void-change', (d) => props.onChange(d.value))}>
      <For each={props.options}>{(o) => <void-segmented-control-item value={o.value}>{o.label}</void-segmented-control-item>}</For>
    </void-segmented-control>
  );
}

/**
 * A dialog that does one thing. It stays open with the reason when that fails,
 * and closes once it is done.
 */
export function ActionDialog(props: {
  title: string;
  /** Without one there is nothing to do, only to read. */
  action?: string;
  color?: Color;
  disabled?: boolean;
  run?: () => Promise<unknown>;
  onClose: () => void;
  /** Instead of closing, once it is done. */
  onDone?: () => void;
  /** More buttons, before those that every dialog has. */
  more?: JSX.Element;
  children?: JSX.Element;
}) {
  const action = createAction();
  const submit = async (e: Event) => {
    e.preventDefault();
    e.stopPropagation(); // a dialog can be opened from inside the form of another
    if (props.run && !props.disabled && (await action.run(props.run))) (props.onDone ?? props.onClose)();
  };
  return (
    <void-dialog prop:open={true} ref={on('void-close', () => props.onClose())}>
      <form onSubmit={submit}>
        <void-dialog-title>{props.title}</void-dialog-title>
        <void-dialog-body>
          <void-stack gap="stack">
            {props.children}
            <Failure error={action.error()} />
          </void-stack>
        </void-dialog-body>
        <void-dialog-actions>
          {props.more}
          <Button variant="ghost" onPress={() => props.onClose()}>
            {COPY.cancel}
          </Button>
          <Show when={props.action}>
            <void-button type="submit" variant="filled" color={props.color ?? 'default'} prop:disabled={action.busy() || (props.disabled ?? false)}>
              {props.action}
            </void-button>
          </Show>
        </void-dialog-actions>
      </form>
    </void-dialog>
  );
}

export const PAGE_SIZE = 25;

/**
 * A list that the service cuts into pages. It gives only the token of the next
 * page, so the pages known are those seen and one more.
 */
export function createList<T>(of: () => string, ask: (page: PageRequest, signal: AbortSignal) => Promise<Page<T>>, size = PAGE_SIZE) {
  const start = { of: '', page: 1, tokens: [''] };
  const [state, setState] = createSignal(start, { ownedWrite: true });
  const place = createMemo(() => (state().of === of() ? state() : { ...start, of: of() }));
  const { answer, reload } = createQuery(
    () => JSON.stringify([of(), place().tokens[place().page - 1]]),
    (key, signal) => ask({ token: (JSON.parse(key) as [string, string])[1], size }, signal),
  );
  return {
    answer,
    reload,
    page: () => place().page,
    /** How many pages there are at least. */
    pages: () => Math.max(place().tokens.length, place().page + (answer().data?.next ? 1 : 0)),
    go(page: number) {
      const now = place();
      const next = answer().data?.next;
      if (page > now.tokens.length && !next) return;
      const tokens = page > now.tokens.length ? [...now.tokens.slice(0, now.page), next!] : now.tokens;
      setState({ ...now, tokens, page: Math.min(page, tokens.length) });
    },
  };
}

export type List<T> = ReturnType<typeof createList<T>>;

export function Pages(props: { list: List<unknown>; label: string }) {
  return (
    <Show when={props.list.pages() > 1}>
      <void-pagination
        aria-label={props.label}
        total={props.list.pages()}
        prop:value={props.list.page()}
        ref={on<{ value: number }>('void-change', (d) => props.list.go(d.value))}
      />
    </Show>
  );
}

/** The table of a list, with its pages. The first column names the row. */
export function ListTable<T>(props: { list: List<T>; label: string; empty: string; columns: readonly string[]; children: (item: T) => JSX.Element }) {
  const data = () => props.list.answer().data;
  return (
    <void-stack>
      <Trouble answer={props.list.answer()} reload={props.list.reload} />
      <Show when={!data() && props.list.answer().loading}>
        <Loading />
      </Show>
      <Show when={data()}>
        <Show when={data()!.items.length > 0} fallback={<Empty>{props.empty}</Empty>}>
          <void-table hoverable stack="" scrollable aria-label={props.label}>
            <table>
              <thead>
                <tr>
                  <For each={props.columns}>{(column, i) => <th data-stack={i() === 0 ? 'title' : column === COPY.actions ? 'actions' : undefined}>{column}</th>}</For>
                </tr>
              </thead>
              <tbody>
                <For each={data()!.items}>{(item) => props.children(item)}</For>
              </tbody>
            </table>
          </void-table>
        </Show>
        <Pages list={props.list as List<unknown>} label={props.label} />
      </Show>
    </void-stack>
  );
}

export function Badge(props: { color?: Color; filled?: boolean; children: string }) {
  return (
    <void-badge size="sm" color={props.color ?? 'default'} variant={props.filled ? 'filled' : 'outline'}>
      {props.children}
    </void-badge>
  );
}

/** What state something is in: a dot, and the word for it. */
export function State(props: { color?: Color; children: string }) {
  return <void-state color={props.color ?? 'default'}>{props.children}</void-state>;
}

/** How much was used and, with a limit, how much of it that is. A limit of 0 is used up from the start. */
function Usage(props: { label: string; used: bigint; limit?: bigint }) {
  return (
    <div class="up-usage">
      <span class="up-used">{count(props.used)}</span>
      <Show when={props.limit !== undefined}>
        <span class="up-limit">{` / ${count(props.limit!)}`}</span>
        <void-progress
          size="sm"
          aria-label={props.label}
          color={props.used >= props.limit! ? 'warning' : 'default'}
          value={props.limit! > 0n ? Number(props.used) : 1}
          max={Number(props.limit) || 1}
        />
      </Show>
    </div>
  );
}

export type Fact = readonly [label: string, value: string | (() => JSX.Element)];

/** How much was used, as one of the facts. What isn't known is left out. */
export const usage = (label: string, used: bigint | undefined, limit: bigint | undefined): Fact => [
  label,
  used === undefined ? '' : () => <Usage label={label} used={used} limit={limit} />,
];

/** Labels and values. A pair without a value is left out. */
export function Facts(props: { of: readonly Fact[] }) {
  const known = () => props.of.filter(([, value]) => value !== '' && value !== NONE);
  return (
    <Show when={known().length > 0}>
      <void-description-list justify="start">
        <dl>
          <For each={known()}>
            {([label, value]) => (
              <div>
                <dt>{label}</dt>
                <dd>{typeof value === 'function' ? value() : value}</dd>
              </div>
            )}
          </For>
        </dl>
      </void-description-list>
    </Show>
  );
}
