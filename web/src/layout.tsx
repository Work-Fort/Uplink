// SPDX-License-Identifier: Apache-2.0
// The page: what is in its middle, and the sheets that are raised over it.
import type { JSX } from '@solidjs/web';
import { createSignal, onCleanup, Show } from 'solid-js';
import { COPY } from './copy';
import { Icon } from './icons';
import { useDesk } from './nav';
import { Button } from './ui';

/** Below this the page has one column. The width is that of the UI: Scope can have a sidebar of its own. */
const PHONE = 768;
/** From here on, a sheet has room next to the list. Below, it lies over it. */
const ROOMY = 1000;
const LOWEST = 320;

/** Follows the room that the UI has, and fills it from top to bottom. */
export function createRoom() {
  const [width, setWidth] = createSignal(window.innerWidth, { ownedWrite: true });
  let stop = () => {};
  const fill = (el: HTMLElement) => {
    const scroller = () => {
      for (let up = el.parentElement; up && up !== document.body; up = up.parentElement) if (/auto|scroll/.test(getComputedStyle(up).overflowY)) return up;
      return undefined;
    };
    const measure = () => {
      if (!el.isConnected) return;
      const around = scroller();
      const top = el.getBoundingClientRect().top;
      const room = around ? around.clientHeight - (top - around.getBoundingClientRect().top + around.scrollTop) : window.innerHeight - (top + window.scrollY);
      el.style.height = `${Math.max(LOWEST, Math.floor(room))}px`;
      setWidth(el.clientWidth || window.innerWidth);
    };
    const observer = typeof ResizeObserver === 'undefined' ? undefined : new ResizeObserver(measure);
    window.addEventListener('resize', measure);
    // It is in the page only after this.
    queueMicrotask(() => {
      measure();
      observer?.observe(el);
      const around = scroller();
      if (around) observer?.observe(around);
    });
    stop = () => {
      window.removeEventListener('resize', measure);
      observer?.disconnect();
    };
  };
  onCleanup(() => stop());
  return { fill, phone: () => width() < PHONE, size: () => (width() < PHONE ? 'phone' : width() < ROOMY ? 'medium' : 'wide') };
}

export function MenuButton() {
  const desk = useDesk();
  return (
    <Button variant="ghost" label={COPY.menu} onPress={desk.menu}>
      <Icon name="menu" size={18} />
    </Button>
  );
}

/** A view in the middle of the page, under its title. */
export function Pane(props: { title: string; search?: () => JSX.Element; filters?: () => JSX.Element; padded?: boolean; children: JSX.Element }) {
  const desk = useDesk();
  return (
    <>
      <Show
        when={desk.phone()}
        fallback={
          <header class="up-head">
            <h1>{props.title}</h1>
            {props.filters?.()}
            {props.search?.()}
          </header>
        }
      >
        <Show
          when={props.search}
          fallback={
            <header class="up-head up-top up-last">
              <MenuButton />
              <h1>{props.title}</h1>
            </header>
          }
        >
          <header class="up-head up-top">
            <MenuButton />
            {props.search!()}
          </header>
          <div class="up-head up-sub">
            <h1>{props.title}</h1>
            {props.filters?.()}
          </div>
        </Show>
      </Show>
      <div class={props.padded ? 'up-scroll up-padded' : 'up-scroll'}>{props.children}</div>
    </>
  );
}

/** A sheet over the right side, which fills a phone. Its bar has at most three controls of its own. */
export function Sheet(props: { kind: 'reading' | 'composer'; label: string; bar?: JSX.Element; onClose: () => void; children: JSX.Element }) {
  const desk = useDesk();
  return (
    <aside
      class={`up-sheet up-${props.kind}`}
      aria-label={props.label}
      tabindex="-1"
      ref={(el: HTMLElement) => {
        // On a phone nothing else is there any more.
        if (desk.phone()) queueMicrotask(() => el.focus({ preventScroll: true }));
      }}
    >
      <header class="up-bar">
        <Show when={desk.phone()}>
          <Button onPress={props.onClose}>
            <Icon name="back" />
            {COPY.back}
          </Button>
        </Show>
        {props.bar}
        <Show when={!desk.phone()}>
          <span class="up-close">
            <Button variant="ghost" label={COPY.close} onPress={props.onClose}>
              <Icon name="close" />
            </Button>
          </span>
        </Show>
      </header>
      {props.children}
    </aside>
  );
}
