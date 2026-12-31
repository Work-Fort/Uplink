// SPDX-License-Identifier: Apache-2.0
// Writes formatted text. The browser edits; what it made is read with rich.ts.
import { createEffect, createSignal, onCleanup, Show, untrack } from 'solid-js';
import { COPY } from './copy';
import { on } from './events';
import { Icon, type IconName } from './icons';
import { editable, formatted, linkTo, make, readHTML, readNodes, saysMore, writeHTML, writeText } from './rich';
import { PlainText } from './body';
import { ActionDialog, Menu, Text } from './ui';

/** A message as text and, only when it has formatting, as HTML. */
export interface Written {
  text: string;
  html: string;
}

const command = (name: string, value?: string) => document.execCommand?.(name, false, value);
const active = (name: string): boolean => document.queryCommandState?.(name) ?? false;

export function Editor(props: { label: string; start: Written; onInput: (now: Written) => void }) {
  const [bold, setBold] = createSignal(false, { ownedWrite: true });
  const [italic, setItalic] = createSignal(false, { ownedWrite: true });
  const [linking, setLinking] = createSignal(false, { ownedWrite: true });
  const [address, setAddress] = createSignal('', { ownedWrite: true });
  let area!: HTMLElement;
  /** Where the user was, also while a menu or the dialog has the focus. */
  let place: Range | undefined;
  let gone = false;

  const look = () => {
    const selection = document.getSelection();
    if (!selection?.rangeCount || !area.contains(selection.anchorNode)) return;
    place = selection.getRangeAt(0).cloneRange();
    setBold(active('bold'));
    setItalic(active('italic'));
  };
  document.addEventListener('selectionchange', look);
  onCleanup(() => {
    gone = true;
    document.removeEventListener('selectionchange', look);
  });

  const back = () => {
    const range = place;
    area.focus({ preventScroll: true });
    if (!range) return;
    const selection = document.getSelection();
    selection?.removeAllRanges();
    selection?.addRange(range);
  };
  const tell = () => {
    const nodes = readNodes(area);
    props.onInput({ text: writeText(nodes), html: formatted(nodes) ? writeHTML(nodes) : '' });
  };
  /** Changes the selected text, and goes on there. */
  const change = (what: () => void) => {
    back();
    command('styleWithCSS', 'false'); // elements, which are kept, and no styles
    what();
    tell();
    look();
  };
  // A menu and a dialog give the focus back to their button when they close.
  const after = (what: () => void) => requestAnimationFrame(() => !gone && what());
  const fromMenu = (...names: string[]) => () => after(() => change(() => names.forEach((name) => command(name))));
  const selected = (what: string) => [...area.querySelectorAll(what)].some((el) => document.getSelection()?.containsNode(el, true));
  const clear = () =>
    after(() =>
      change(() => {
        command('removeFormat');
        command('unlink');
        for (let depth = 0; depth < 8 && selected('li, blockquote'); depth++) command('outdent');
        if (selected('h1, h2, h3, pre')) command('formatBlock', 'div');
      }),
    );

  const linkHere = () => {
    const at = place?.startContainer;
    const el = at instanceof Element ? at : at?.parentElement;
    const link = el?.closest('a');
    return link && area.contains(link) ? link : undefined;
  };
  const link = (to: string) =>
    change(() => {
      const selection = document.getSelection();
      if (!selection) return;
      const known = linkHere();
      if (selection.isCollapsed && known) selection.selectAllChildren(known);
      else if (selection.isCollapsed) {
        const text = to.replace(/^mailto:/, '');
        command('insertText', text);
        const { focusNode, focusOffset } = selection;
        if (focusNode && focusOffset >= text.length) selection.setBaseAndExtent(focusNode, focusOffset - text.length, focusNode, focusOffset);
      }
      command('createLink', to);
      selection.collapseToEnd();
    });

  createEffect(
    () => props.start,
    (start) => {
      area.replaceChildren(make(editable(start.html, start.text)));
      place = undefined;
    },
  );

  const mark = (label: string, icon: IconName, name: string, pressed: () => boolean) => (
    <void-toggle size="sm" value={name} aria-label={label} title={label} prop:pressed={pressed()} ref={on('void-change', () => change(() => command(name)))}>
      <Icon name={icon} size={18} />
    </void-toggle>
  );
  return (
    <div class="up-text">
      <void-toolbar label={COPY.formatting} class="up-format" onMouseDown={(e: Event) => e.preventDefault()}>
        {mark(COPY.bold, 'bold', 'bold', bold)}
        {mark(COPY.italic, 'italic', 'italic', italic)}
        <void-button
          variant="ghost"
          size="sm"
          aria-label={COPY.link}
          title={COPY.link}
          ref={on('void-click', () => {
            setAddress(linkHere()?.getAttribute('href') ?? '');
            setLinking(true);
          })}
        >
          <Icon name="link" />
        </void-button>
        <Menu
          label={COPY.formatting}
          items={[
            { value: 'underline', label: COPY.underline, run: fromMenu('underline') },
            { value: 'bullets', label: COPY.bulletList, run: fromMenu('insertUnorderedList') },
            { value: 'numbers', label: COPY.numberedList, run: fromMenu('insertOrderedList') },
            { value: 'clear', label: COPY.clearFormatting, run: clear },
          ]}
        />
      </void-toolbar>
      <div
        class="up-editor"
        contenteditable="true"
        role="textbox"
        aria-multiline="true"
        aria-label={untrack(() => props.label)}
        ref={(el: HTMLElement) => {
          area = el;
          el.addEventListener('focus', () => command('defaultParagraphSeparator', 'div'), { once: true });
          el.addEventListener('input', tell);
          // Only text comes in from outside: the markup of a page could load something.
          el.addEventListener('beforeinput', (e) => {
            if (e.inputType !== 'insertFromPaste' && e.inputType !== 'insertFromDrop') return;
            e.preventDefault();
            const text = e.dataTransfer?.getData('text/plain') ?? e.data;
            if (text) command('insertText', text);
          });
        }}
      />
      <Show when={linking()}>
        <ActionDialog
          title={COPY.link}
          action={COPY.link}
          disabled={!linkTo(address())}
          run={async () => {}}
          onClose={() => {
            setLinking(false);
            after(back);
          }}
          onDone={() => {
            const to = linkTo(address());
            setLinking(false);
            after(() => link(to));
          }}
        >
          <Text label={COPY.linkURL} value={address()} onInput={setAddress} />
        </ActionDialog>
      </Show>
    </div>
  );
}

function Formatted(props: { html: string }) {
  let el!: HTMLElement;
  createEffect(
    () => props.html,
    (html) => el.replaceChildren(make(readHTML(html), true)),
  );
  return (
    <void-prose
      ref={(prose: HTMLElement) => {
        el = prose;
      }}
    />
  );
}

/** What a draft says, read-only and with its formatting. */
export function DraftBody(props: { text: string; html: string }) {
  return (
    <>
      <Show when={props.html}>
        <Formatted html={props.html} />
      </Show>
      <Show when={!props.html || saysMore(props.text, props.html)}>
        <PlainText text={props.text} />
      </Show>
    </>
  );
}
