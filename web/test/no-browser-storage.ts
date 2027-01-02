// SPDX-License-Identifier: Apache-2.0
// Runs before every test file. The app keeps nothing in the browser: what a person set
// is in the service's database. Whatever touches the storage of the browser throws
// here, and fails its test also when the code catches that.
import { afterEach } from 'vitest';

/** What was touched in the test that runs. */
export const touched: string[] = [];

/** What keeps something in the browser, as a property of the window. */
export const STORAGE = ['localStorage', 'sessionStorage', 'indexedDB', 'caches', 'cookieStore', 'openDatabase'] as const;

const trap = (on: object, name: string) => {
  const refuse = (): never => {
    touched.push(name);
    throw new Error(`${name} is browser storage: save it with the service`);
  };
  Object.defineProperty(on, name, { configurable: true, enumerable: false, get: refuse, set: refuse });
};
// jsdom's own window is another object than the global one.
for (const on of new Set<object>([globalThis, window, document.defaultView!])) for (const name of STORAGE) trap(on, name);
trap(document, 'cookie');

afterEach(() => {
  const names = touched.splice(0);
  if (names.length > 0) throw new Error(`the test used browser storage: ${names.join(', ')}`);
});
