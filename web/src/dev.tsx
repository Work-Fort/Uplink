// SPDX-License-Identifier: Apache-2.0
// The UI without Scope, for `pnpm dev`. Scope otherwise brings the theme and
// the components, so a build leaves the theme out. ?theme=light|dark sets it.
import '@voidable/ui';
import { mount } from './index';

if (import.meta.env.DEV) void import('@voidable/theme/dist/void.css');

const theme = new URLSearchParams(window.location.search).get('theme');
if (theme) document.documentElement.setAttribute('data-theme', theme);

const { pathname, search } = window.location;
mount(document.getElementById('root')!, {
  apiBase: '',
  connected: true,
  route: pathname.startsWith('/uplink') ? pathname + search : '/uplink',
});
