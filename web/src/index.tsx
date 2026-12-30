// SPDX-License-Identifier: Apache-2.0
// What Scope loads: the module's contract is in Scope's service-contract.md.
import { render } from '@solidjs/web';
import { App } from './app';
import { createClient } from './client';

export interface MountProps {
  fort?: string;
  apiBase?: string;
  connected: boolean;
  route?: string;
}

/** The same as in the service's /ui/health. */
export const manifest = {
  name: 'uplink',
  label: 'Uplink',
  route: '/uplink',
  display: 'nav',
  icon: 'mail',
} as const;

const mounted = new WeakMap<HTMLElement, () => void>();

export function mount(el: HTMLElement, props: MountProps): void {
  unmount(el);
  const client = createClient(props.apiBase ?? '');
  mounted.set(el, render(() => <App client={client} fort={props.fort} route={props.route} />, el));
}

export function unmount(el: HTMLElement): void {
  mounted.get(el)?.();
  mounted.delete(el);
}
