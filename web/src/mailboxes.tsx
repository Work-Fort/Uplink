// SPDX-License-Identifier: Apache-2.0
import { For, Show } from 'solid-js';
import { MailboxClass, type Mailbox } from '@workfort/proto';
import { COPY, NONE } from './copy';
import { Badge, Choice, Pages, type List } from './ui';

/** A list of mailboxes says this only of those that the caller may read. */
export const readable = (m: Mailbox): boolean => m.unreadCount !== undefined;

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
  /** Leaves out those that the caller only manages. */
  onlyReadable?: boolean;
}) {
  const options = () => {
    const page = (props.list.answer().data?.items ?? []).filter((m) => !props.onlyReadable || readable(m));
    const found = page.map((m) => ({ value: m.id, label: m.unreadCount ? `${m.name} (${m.unreadCount})` : m.name }));
    if (found.some((o) => o.value === props.value)) return found;
    return [{ value: props.value, label: props.chosen?.name || props.value || NONE }, ...found];
  };
  return (
    <void-stack gap="stack">
      <Choice label={COPY.mailbox} value={props.value} options={options()} onChange={(id) => id && props.onChange(id)} />
      <Pages list={props.list as List<unknown>} label={COPY.mailbox} />
      <Show when={props.chosen && props.chosen.id === props.value && (props.chosen.sensitive || props.chosen.mailboxClass === MailboxClass.AGENT)}>
        <void-actions>
          <MailboxBadges of={props.chosen!} />
        </void-actions>
      </Show>
    </void-stack>
  );
}
