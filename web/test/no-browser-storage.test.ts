// SPDX-License-Identifier: Apache-2.0
// The app keeps nothing in the browser. Its state belongs in the service's database.
import { expect, it } from 'vitest';
import { STORAGE, touched } from './no-browser-storage';

const sources = import.meta.glob<string>(['../src/**/*', '../index.html'], { eager: true, query: '?raw', import: 'default' });

const BANNED = new RegExp(`\\b(?:${STORAGE.join('|')})\\b|\\bdocument\\s*(?:\\?\\.|!?\\.|(?:\\?\\.)?\\[\\s*['"\`])\\s*cookie\\b`, 'g');
const banned = (source: string) => source.match(BANNED) ?? [];

it('no source names browser storage', () => {
  const files = Object.keys(sources);
  expect(files.length).toBeGreaterThan(20);
  expect(files).toContain('../index.html');
  const found = files.flatMap((file) => banned(sources[file]!).map((name) => `${file}: ${name}`));
  expect(found).toEqual([]);
});

it.each([
  'localStorage.getItem("a")',
  'window.sessionStorage',
  "globalThis['indexedDB']",
  'await caches.open("a")',
  'cookieStore.set("a", "b")',
  'document.cookie = "a=b"',
  'document\n  .cookie',
  "document['cookie']",
  'document?.cookie',
  'openDatabase("a")',
])('finds %s', (source) => expect(banned(source)).toHaveLength(1));

it.each([...STORAGE, 'cookie'])('%s throws in every test', (name) => {
  const owners: any[] = name === 'cookie' ? [document] : [globalThis, window, document.defaultView];
  for (const owner of owners) {
    expect(() => owner[name]).toThrow('browser storage');
    expect(() => (owner[name] = 'a')).toThrow('browser storage');
  }
  // Each is counted, which fails a test that catches the error.
  expect(touched.splice(0)).toEqual(owners.flatMap(() => [name, name]));
});
