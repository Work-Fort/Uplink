// SPDX-License-Identifier: Apache-2.0
// The UI without Scope, for `pnpm dev`. Scope otherwise brings the theme and
// the components, so a build leaves the theme out. ?theme=light|dark sets
// the scheme, and ?look=aurora one of the other themes that ship.
import '@voidable/ui';
import { mount } from './index';

if (import.meta.env.DEV) void import('@voidable/theme/dist/void.css');

const asked = new URLSearchParams(window.location.search);
const theme = asked.get('theme');
if (theme) document.documentElement.setAttribute('data-theme', theme);
if (import.meta.env.DEV && asked.get('look') === 'aurora') {
  void import('@voidable/theme/dist/themes/aurora.css');
  document.documentElement.setAttribute('data-void-theme', 'aurora');
}

const { pathname, search } = window.location;
mount(document.getElementById('root')!, {
  apiBase: '',
  connected: true,
  route: pathname.startsWith('/uplink') ? pathname + search : '/uplink',
});
