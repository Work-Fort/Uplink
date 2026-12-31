// SPDX-License-Identifier: Apache-2.0
// Mail as rows of two lines, which a list of any folder is made of.
import type { JSX } from '@solidjs/web';
import { For, Show } from 'solid-js';
import type { Timestamp } from '@bufbuild/protobuf/wkt';
import { timestampDate } from '@bufbuild/protobuf/wkt';
import { COPY } from './copy';
import { brief, initials, when } from './format';
import { Icon } from './icons';
import { Link } from './nav';
import type { Place } from './route';
import { Badge, Empty, Loading, Pages, Trouble, type List } from './ui';

const TONES = ['info', 'success', 'highlight', 'warning', 'notice'] as const;

/** Whoever it stands for has the same color everywhere, so that a list can be scanned by it. */
export function tone(of: string): (typeof TONES)[number] {
  let n = 0x811c9dc5; // FNV-1a, whose high bits are the well mixed ones
  for (const c of of.toLowerCase()) n = Math.imul(n ^ c.codePointAt(0)!, 0x01000193);
  return TONES[(n >>> 16) % TONES.length]!;
}

/** `of` is what the color comes from: the address, since anyone can take a name. */
export function Avatar(props: { name: string; of: string; size?: 'sm' | 'md' }) {
  return <void-avatar initials={initials(props.name)} size={props.size ?? 'md'} aria-hidden="true" data-tone={tone(props.of)} />;
}

export function Time(props: { at: Timestamp | undefined; full?: boolean }) {
  return (
    <time datetime={props.at && timestampDate(props.at).toISOString()} title={when(props.at)}>
      {props.full ? when(props.at) : brief(props.at)}
    </time>
  );
}

export function MailRow(props: {
  /** Undefined where there is nothing to open yet. */
  to: Place | undefined;
  open: boolean;
  who: string;
  /** The address behind it. */
  address: string;
  subject: string;
  preview?: string;
  at: Timestamp | undefined;
  unread?: boolean;
  /** Undefined where nothing can be starred. */
  starred?: boolean;
  files: number;
  imported?: boolean;
  byAgent?: boolean;
  /** After who it is about. */
  badge?: JSX.Element;
  /** What became of it, at the end of the second line. */
  status?: JSX.Element;
}) {
  return (
    <void-list-item prop:selected={props.open} class={props.unread ? 'up-mail up-unread' : 'up-mail'}>
      <Show when={props.unread} fallback={<span class="up-dot" />}>
        <span class="up-dot" role="img" aria-label={COPY.unread} />
      </Show>
      <Avatar name={props.who} of={props.address || props.who} />
      <div class="up-lines">
        <div class="up-line">
          <span class="up-who" title={props.address}>
            {props.who}
          </span>
          <Show when={props.byAgent}>
            <Badge color="notice">{COPY.byAgent}</Badge>
          </Show>
          <Show when={props.imported}>
            <Badge>{COPY.importedBadge}</Badge>
          </Show>
          {props.badge}
          <span class="up-marks">
            <Show when={props.files > 0}>
              <span role="img" aria-label={`${COPY.attachments} ${props.files}`}>
                <Icon name="clip" size={14} />
              </span>
            </Show>
            <Show when={props.starred} fallback={<Show when={props.starred === false}>{<span class="up-star"><Icon name="star" size={14} /></span>}</Show>}>
              <span class="up-star up-on" role="img" aria-label={COPY.starred}>
                <Icon name="star" size={14} filled />
              </span>
            </Show>
          </span>
          <Time at={props.at} />
        </div>
        <div class="up-line">
          <Show when={props.to} fallback={<span class="up-what">{props.subject}</span>}>
            {(to) => (
              <Link class="up-what" to={to()}>
                {props.subject}
              </Link>
            )}
          </Show>
          <Show when={props.preview}>
            <span class="up-preview">{props.preview}</span>
          </Show>
          <Show when={props.status}>
            <span class="up-status">{props.status}</span>
          </Show>
        </div>
      </div>
    </void-list-item>
  );
}

/** The rows of a list, with its pages. */
export function MailList<T>(props: { list: List<T>; label: string; empty: string; children: (item: T) => JSX.Element }) {
  const data = () => props.list.answer().data;
  return (
    <>
      <Show when={props.list.answer().error}>
        <div class="up-note">
          <Trouble answer={props.list.answer()} reload={props.list.reload} />
        </div>
      </Show>
      <Show when={!data() && props.list.answer().loading}>
        <div class="up-note">
          <Loading />
        </div>
      </Show>
      <Show when={data()}>
        <Show
          when={data()!.items.length > 0}
          fallback={
            <div class="up-note">
              <Empty>{props.empty}</Empty>
            </div>
          }
        >
          <void-list aria-label={props.label}>
            <For each={data()!.items}>{(item) => props.children(item)}</For>
          </void-list>
        </Show>
        <div class="up-pages">
          <Pages list={props.list as List<unknown>} label={props.label} />
        </div>
      </Show>
    </>
  );
}
