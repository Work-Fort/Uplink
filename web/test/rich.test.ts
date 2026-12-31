// SPDX-License-Identifier: Apache-2.0
import { describe, expect, it } from 'vitest';
import { editable, formatted, linkTo, make, readHTML, readNodes, readText, saysMore, writeHTML, writeText } from '../src/rich';

const shown = (html: string, reading = false) => {
  const el = document.createElement('div');
  el.append(make(readHTML(html), reading));
  return el;
};

describe('HTML of a draft', () => {
  it.each([
    '<p>Hello <b>Kim</b> &amp; <i>Lee</i></p>',
    '<div>One</div><div><br></div><div>Two<br>three</div>',
    '<ul><li>a</li><li><u>b</u><ol><li>c</li></ol></li></ul>',
    '<blockquote><p>1 &lt; 2</p></blockquote><pre>  a\n   b</pre>',
    '<p>See <a href="https://example.org/?a=1&amp;b=2">this</a></p>',
  ])('stays as it is: %s', (html) => {
    expect(writeHTML(readHTML(html))).toBe(html);
    expect(writeHTML(readNodes(shown(html)))).toBe(html);
  });

  it.each([
    '<script>x()</script><img src=x onerror=x()><svg onload=x()>',
    '<a href="javascript:x()">a</a><a href="data:text/html,x">b</a><a href="//x.example">c</a>',
    '<b onclick="x()" style="background:url(https://x.example)">a</b><iframe src="https://x.example"></iframe>',
    '<p title="</p><script>x()</script>">a</p><a href=\'javascript:x()\'>b</a><style>*{}</style>',
    '<<b>b</b><form action="https://x.example"><input></form>',
  ])('makes only known elements of %s', (html) => {
    const el = shown(html);
    expect([...el.querySelectorAll('*')].filter((e) => !['p', 'b'].includes(e.localName) || e.attributes.length > 0)).toEqual([]);
  });

  it('says where links go, and opens them outside', () => {
    const el = shown('<a href="https://example.org/">https://bank.example/</a>', true);
    expect(el.textContent).toBe('https://bank.example/ (https://example.org/)');
    expect(el.querySelector('a')!.outerHTML).toBe('<a href="https://example.org/" target="_blank" rel="noopener noreferrer">https://bank.example/</a>');
  });

  it('is plain text, too', () => {
    const text = (html: string) => writeText(readHTML(html));
    expect(text('<p>Hello <b>Kim</b></p>\n<ul>\n<li>a</li>\n<li>b<ol><li>c</li><li>d</li></ol></li>\n</ul>\n<p>See <a href="https://example.org/">this</a></p>')).toBe(
      'Hello Kim\n\n- a\n- b\n  1. c\n  2. d\n\nSee this (https://example.org/)',
    );
    expect(text('<blockquote><div>a</div><div>b</div></blockquote><a href="mailto:kim@example.org">kim@example.org</a>')).toBe('> a\n> b\nkim@example.org');
  });

  it('shows a reviewer text that only the plain part has', () => {
    const html = '<p>Hello <b>Kim</b>, <a href="https://example.org/">this</a></p>';
    expect(saysMore(writeText(readHTML(html)), html)).toBe(false);
    expect(saysMore('Hello Kim, this (https://example.org/). Pay 100.', html)).toBe(true);
  });
});

it('plain text keeps every line', () => {
  for (const text of ['', 'One', 'One\nTwo\n', '\n\n> a\n>  b\n', 'a <b>b</b>']) {
    const nodes = editable('', text);
    expect(writeText(nodes)).toBe(text);
    expect(writeText(readNodes(make(nodes)))).toBe(text);
    expect(formatted(nodes)).toBe(false);
  }
  expect(formatted(readText('a'))).toBe(false);
  expect(formatted(editable('Hi <b>Kim</b><p>x</p>', ''))).toBe(true);
  expect(writeHTML(editable('Hi <b>Kim</b><p>x</p>', ''))).toBe('<div>Hi <b>Kim</b></div><p>x</p>');
  expect(writeHTML([{ tag: 'div', of: [' a  b'] }])).toBe('<div>\u00a0a\u00a0 b</div>');
});

it('a link is an address of the web or of mail', () => {
  expect(['example.org/a', ' HTTPS://example.org ', 'kim@example.org', 'mailto:kim@example.org', 'example.org:8080', 'http://localhost:1'].map(linkTo)).toEqual([
    'https://example.org/a',
    'https://example.org',
    'mailto:kim@example.org',
    'mailto:kim@example.org',
    'https://example.org:8080',
    'http://localhost:1',
  ]);
  for (const bad of ['', 'plans', 'javascript:alert(1)', 'data:text/html,x', 'file:///etc/passwd', 'https://a b.example', '//example.org']) expect(linkTo(bad), bad).toBe('');
});
