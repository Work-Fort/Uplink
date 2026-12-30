// SPDX-License-Identifier: Apache-2.0
// The body of a message. Mail is untrusted: it becomes text in the elements
// below, never markup, and nothing in it is loaded.
import { For, Show } from 'solid-js';
import type { BodyBlock, BodyLink, BodySpan } from '@workfort/proto';
import { COPY } from './copy';

/** The service allows 8. */
const DEEPEST = 16;

/** Only http(s) and mailto, checked again here. */
export function validLink(href: string): boolean {
  if (!/^[\x21-\x7e]+$/.test(href) || href.includes('\\')) return false;
  if (href.startsWith('mailto:')) return href.length > 'mailto:'.length;
  if (!/^https?:\/\/[^/?#@]+(?:[/?#]|$)/.test(href)) return false;
  try {
    const url = new URL(href);
    return url.hostname !== '' && url.username === '' && url.password === '';
  } catch {
    return false;
  }
}

function spansOK(spans: readonly BodySpan[], depth: number): boolean {
  return (
    depth <= DEEPEST &&
    spans.every(({ span }) => {
      if (span.case === 'emphasis') return spansOK(span.value.spans, depth + 1);
      if (span.case === 'link') return validLink(span.value.href);
      return span.case === 'text';
    })
  );
}

/** Blocks with something unknown or invalid aren't shown: the text is. */
export function blocksOK(blocks: readonly BodyBlock[], depth = 1): boolean {
  return (
    depth <= DEEPEST &&
    blocks.every(({ block }) => {
      if (block.case === 'paragraph') return spansOK(block.value.spans, depth + 1);
      if (block.case === 'list') return block.value.items.every((i) => blocksOK(i.blocks, depth + 1));
      return block.case === 'quote' && blocksOK(block.value.blocks, depth + 1);
    })
  );
}

/** A link that says where it goes. */
function Outside(props: { link: BodyLink }) {
  const text = () => props.link.text.trim() || props.link.href;
  return (
    <>
      <a href={props.link.href} target="_blank" rel="noopener noreferrer" title={COPY.opensOutside}>
        <bdi>{text()}</bdi>
      </a>
      <Show when={text() !== props.link.href}>
        {' '}
        <span data-void-type="caption">({props.link.href})</span>
      </Show>
    </>
  );
}

function Spans(props: { of: readonly BodySpan[] }) {
  return (
    <For each={props.of}>
      {({ span }) => {
        if (span.case === 'emphasis') {
          const { strong, spans } = span.value;
          return strong ? (
            <strong>
              <Spans of={spans} />
            </strong>
          ) : (
            <em>
              <Spans of={spans} />
            </em>
          );
        }
        if (span.case === 'link') return <Outside link={span.value} />;
        return <>{span.value}</>;
      }}
    </For>
  );
}

function Blocks(props: { of: readonly BodyBlock[] }) {
  return (
    <For each={props.of}>
      {({ block }) => {
        if (block.case === 'list') {
          const { ordered, items } = block.value;
          const rows = () => (
            <For each={items}>
              {(item) => (
                <li>
                  <Blocks of={item.blocks} />
                </li>
              )}
            </For>
          );
          return ordered ? <ol>{rows()}</ol> : <ul>{rows()}</ul>;
        }
        if (block.case === 'quote') {
          return (
            <blockquote>
              <Blocks of={block.value.blocks} />
            </blockquote>
          );
        }
        return <p>{block.case === 'paragraph' && <Spans of={block.value.spans} />}</p>;
      }}
    </For>
  );
}

/** Text as it was written, with its line breaks. */
export function PlainText(props: { text: string }) {
  return <void-prose preserve>{props.text}</void-prose>;
}

export function Body(props: { text: string; blocks: readonly BodyBlock[] }) {
  return (
    <Show when={props.blocks.length > 0 && blocksOK(props.blocks)} fallback={<PlainText text={props.text} />}>
      <void-prose>
        <Blocks of={props.blocks} />
      </void-prose>
    </Show>
  );
}
