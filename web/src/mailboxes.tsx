// SPDX-License-Identifier: Apache-2.0
import { createSignal, For, Show } from 'solid-js';
import { MailboxClass, type Mailbox } from '@workfort/proto';
import { COPY, NONE } from './copy';
import { MANY } from './form';
import { useDesk } from './nav';
import { Badge, Choice, createList, Pages, type List } from './ui';

/** A list of mailboxes says this only of those that the caller may read. */
export const readable = (m: Mailbox): boolean => m.unreadCount !== undefined;

/** One whose agent can be allowed to send, by somebody who may read it too. */
export const ofAgent = (m: Mailbox): boolean => m.mailboxClass === MailboxClass.AGENT && readable(m);

export function MailboxBadges(props: { of: Mailbox }) {
  const badges = () => [
    ...(props.of.sensitive ? [COPY.sensitive] : []),
    ...(props.of.mailboxClass === MailboxClass.AGENT ? [COPY.agent] : []),
  ];
  return <For each={badges()}>{(label) => <Badge color={label === COPY.sensitive ? 'warning' : 'info'}>{label}</Badge>}</For>;
}

/** Chooses one of any number of mailboxes, a page of them at a time. */
export function MailboxPicker(props: {
  list: List<Mailbox>;
  value: string;
  /** The chosen one, which may be on another page. */
  chosen?: Mailbox;
  onChange: (id: string) => void;
  /** Leaves out the others. */
  only?: (m: Mailbox) => boolean;
  /** What it is chosen for, when that isn't just to look at it. */
  label?: string;
}) {
  const options = () => {
    const page = (props.list.answer().data?.items ?? []).filter((m) => props.only?.(m) ?? true);
    const found = page.map((m) => ({ value: m.id, label: m.unreadCount ? `${m.name} (${m.unreadCount})` : m.name }));
    if (found.some((o) => o.value === props.value)) return found;
    return [{ value: props.value, label: props.chosen?.name || props.value || NONE }, ...found];
  };
  return (
    <void-stack gap="stack">
      <Choice label={props.label ?? COPY.mailbox} value={props.value} options={options()} onChange={(id) => id && props.onChange(id)} />
      <Pages list={props.list as List<unknown>} label={props.label ?? COPY.mailbox} />
      <Show when={props.chosen && props.chosen.id === props.value && (props.chosen.sensitive || props.chosen.mailboxClass === MailboxClass.AGENT)}>
        <void-cluster>
          <MailboxBadges of={props.chosen!} />
        </void-cluster>
      </Show>
    </void-stack>
  );
}

/** Chooses one for a form, among all that the caller can see. */
export function PickMailbox(props: { label?: string; value: string; onChange: (id: string) => void }) {
  const { client } = useDesk();
  const list = createList(
    () => 'pick',
    (page, signal) => client.mailboxes(page, signal),
    MANY,
  );
  const [chosen, setChosen] = createSignal<Mailbox | undefined>(undefined, { ownedWrite: true });
  return (
    <MailboxPicker
      label={props.label}
      list={list}
      value={props.value}
      chosen={chosen()}
      onChange={(id) => {
        setChosen(() => list.answer().data?.items.find((m) => m.id === id));
        props.onChange(id);
      }}
    />
  );
}
