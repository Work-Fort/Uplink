// SPDX-License-Identifier: Apache-2.0
// The inbox in three parts: what is important and unread, what is starred, and the rest.
import type { JSX } from '@solidjs/web';
import { createMemo, createSignal, For, Show, untrack } from 'solid-js';
import { DeliveryFolder, MailboxEventKind as Kind, PriorityInboxSection, type DeliverySummary } from '@workfort/proto';
import type { Client } from './client';
import { COPY } from './copy';
import { on } from './events';
import { useDesk } from './nav';
import { createQuery } from './query';
import { Button, Empty, Loading, Trouble, useChanges, useLive } from './ui';

/** The most that the service gives at once. */
const FULL = 100;
/** How many messages are read of each part before somebody asks for more. */
const DEEP = 500;
/** How many rows of the rest are shown at first, and added each time. */
const ROWS = 50;
/** How long the list waits to hear which parts are folded, in milliseconds. */
const PATIENCE = 5_000;

interface Part {
  items: DeliverySummary[];
  /** The service has more of them. */
  more: boolean;
}

export interface Priority {
  important: Part;
  starred: Part;
  rest: Part;
}

/** Each message is in the first part that it fits, so that none is there twice. */
export async function readPriority(client: Client, mailbox: string, q: string, reach: number, signal: AbortSignal): Promise<Priority> {
  const read = async (filter: { unread?: boolean; important?: boolean; starred?: boolean }, most: number): Promise<Part> => {
    const items: DeliverySummary[] = [];
    let token = '';
    do {
      const got = await client.deliveries(mailbox, { folder: DeliveryFolder.INBOX, q, ...filter }, { token, size: FULL }, signal);
      items.push(...got.items);
      token = got.next;
    } while (token && items.length < most);
    return { items, more: token !== '' };
  };
  const [important, starred, all] = await Promise.all([read({ important: true, unread: true }, DEEP), read({ starred: true }, DEEP), read({}, reach)]);
  const parts: Priority = { important: { items: [], more: important.more }, starred: { items: [], more: starred.more }, rest: { items: [], more: all.more } };
  const seen = new Set<string>();
  for (const d of [...important.items, ...starred.items, ...all.items]) {
    if (seen.has(d.id)) continue;
    seen.add(d.id);
    (d.isImportant && d.isRead === false ? parts.important : d.isStarred ? parts.starred : parts.rest).items.push(d);
  }
  return parts;
}

/**
 * Leaves the open message among the important ones that it was opened from, so that
 * the list doesn't move under whoever reads it. `before` is what was shown last.
 */
export function holdOpen(now: Priority, before: Priority | undefined, isOpen: (id: string) => boolean): Priority {
  const was = before?.important.items ?? [];
  const at = was.findIndex((d) => isOpen(d.id));
  if (at < 0) return now;
  const { id } = was[at]!;
  const { important, starred, rest } = now;
  if (important.items.some((d) => d.id === id)) return now;
  const found = [...starred.items, ...rest.items].find((d) => d.id === id);
  // It left the inbox, unless it is only further down than was read.
  if (!found && !rest.more) return now;
  // Somebody said that it isn't important.
  if (found && !found.isImportant) return now;
  // Where it was: before the next one that is still there.
  const after = new Set(was.slice(at + 1).map((d) => d.id));
  const next = important.items.findIndex((d) => after.has(d.id));
  const items = [...important.items];
  items.splice(next < 0 ? items.length : next, 0, found ?? { ...was[at]!, isRead: true });
  const without = (part: Part): Part => ({ ...part, items: part.items.filter((d) => d.id !== id) });
  return { important: { ...important, items }, starred: without(starred), rest: without(rest) };
}

const SECTIONS = { important: PriorityInboxSection.IMPORTANT, starred: PriorityInboxSection.STARRED, rest: PriorityInboxSection.REST } as const;

/**
 * Which parts are folded, in every mailbox. The service keeps that for the person.
 * What is folded here shows at once, also when it can't be saved.
 */
export function createFolds(client: Client) {
  const [folded, setFolded] = createSignal<readonly PriorityInboxSection[] | undefined>(undefined, { ownedWrite: true });
  let now: readonly PriorityInboxSection[] = [];
  let known = false;
  let loading = false;
  let saving = false;
  const unsaved = new Map<PriorityInboxSection, boolean>();

  const show = (next: readonly PriorityInboxSection[]) => setFolded((now = next));
  const read = async () => {
    const kept = (await client.preferences(AbortSignal.timeout(PATIENCE))).foldedPrioritySections;
    known = true;
    show(Object.values(SECTIONS).filter((s) => unsaved.get(s) ?? kept.includes(s)));
  };
  // One request at a time, so that the last choice is the one that stays.
  const save = async () => {
    if (saving) return;
    saving = true;
    try {
      while (unsaved.size > 0) {
        if (!known) await read(); // or this would open what was folded elsewhere
        const sent = [...unsaved];
        await client.updatePreferences(now);
        for (const [section, fold] of sent) if (unsaved.get(section) === fold) unsaved.delete(section);
      }
    } catch {
      // It goes along with the next one.
    } finally {
      saving = false;
    }
  };
  return {
    /** Undefined until it is known, or can't be. */
    folded,
    async load() {
      if (known || loading) return;
      loading = true;
      try {
        await read();
      } catch {
        show(now);
      } finally {
        loading = false;
      }
    },
    fold(section: PriorityInboxSection, fold: boolean) {
      if (now.includes(section) === fold) return;
      unsaved.set(section, fold);
      show(fold ? [...now, section] : now.filter((s) => s !== section));
      void save();
    },
  };
}

function Section(props: { name: keyof Priority; label: string; part: Part; shown?: number; children: (d: DeliverySummary) => JSX.Element; foot?: JSX.Element }) {
  const { folds } = useDesk();
  const section = untrack(() => SECTIONS[props.name]);
  return (
    <void-collapsible
      class="up-section"
      prop:open={!folds.folded()?.includes(section)}
      ref={(el: HTMLElement) => {
        on('void-open', () => folds.fold(section, false))(el);
        on('void-close', () => folds.fold(section, true))(el);
      }}
    >
      <void-collapsible-trigger>
        {props.label}
        <span class="up-count">{`${props.part.items.length}${props.part.more ? '+' : ''}`}</span>
      </void-collapsible-trigger>
      <void-collapsible-content>
        <void-list aria-label={props.label}>
          <For each={props.part.items.slice(0, props.shown)}>{(d) => props.children(d)}</For>
        </void-list>
        {props.foot}
      </void-collapsible-content>
    </void-collapsible>
  );
}

export function PriorityList(props: { mailbox: string; q: string; children: (d: DeliverySummary) => JSX.Element }) {
  const desk = useDesk();
  void desk.folds.load();
  const key = createMemo(() => JSON.stringify([props.mailbox, props.q]));
  // How far somebody went, which counts only for what they looked at.
  const start = { of: '', rows: ROWS };
  const [went, setWent] = createSignal(start, { ownedWrite: true });
  const rows = () => (went().of === key() ? went().rows : ROWS);
  let reach = { of: '', most: DEEP };
  const { answer, reload } = createQuery(key, (of, signal) => {
    if (reach.of !== of) reach = { of, most: DEEP };
    const [mailbox, q] = JSON.parse(of) as [string, string];
    return readPriority(desk.client, mailbox, q, reach.most, signal);
  });
  useLive([Kind.DELIVERY_CREATED, Kind.DELIVERY_UPDATED], reload);
  useChanges(reload);
  const data = createMemo((before: Priority | undefined) => {
    const now = answer().data;
    return now && holdOpen(now, before, (id) => desk.isOpen('inbox', id));
  });
  // Not before it is known what is folded, or it would fold under whoever reads it.
  const ready = () => data() !== undefined && desk.folds.folded() !== undefined;
  const more = () => {
    const { rest } = data()!;
    const next = rows() + ROWS;
    setWent({ of: key(), rows: next });
    if (rest.more && next >= rest.items.length) {
      reach.most += DEEP;
      reload();
    }
  };
  const none = () => {
    const d = data()!;
    return d.important.items.length + d.starred.items.length + d.rest.items.length === 0;
  };
  return (
    <>
      <Show when={answer().error}>
        <div class="up-note">
          <Trouble answer={answer()} reload={reload} />
        </div>
      </Show>
      <Show when={!ready() && (data() || answer().loading)}>
        <div class="up-note">
          <Loading />
        </div>
      </Show>
      <Show when={ready()}>
        <Show
          when={!none()}
          fallback={
            <div class="up-note">
              <Empty>{props.q ? COPY.emptySearch : COPY.emptyFolder}</Empty>
            </div>
          }
        >
          <Show when={data()!.important.items.length > 0}>
            <Section name="important" label={COPY.importantAndUnread} part={data()!.important}>
              {props.children}
            </Section>
          </Show>
          <Show when={data()!.starred.items.length > 0}>
            <Section name="starred" label={COPY.starred} part={data()!.starred}>
              {props.children}
            </Section>
          </Show>
          {/* Its button is the only way to what is further down. */}
          <Show when={data()!.rest.items.length > 0 || data()!.rest.more}>
            <Section
              name="rest"
              label={COPY.everythingElse}
              part={data()!.rest}
              shown={rows()}
              foot={
                <Show when={data()!.rest.more || data()!.rest.items.length > rows()}>
                  <div class="up-pages">
                    <Button onPress={more}>{COPY.showMore}</Button>
                  </div>
                </Show>
              }
            >
              {props.children}
            </Section>
          </Show>
        </Show>
      </Show>
    </>
  );
}
