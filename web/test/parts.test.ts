// SPDX-License-Identifier: Apache-2.0
import { describe, expect, it } from 'vitest';
import { QuarantineReason, QuarantineReasonSchema, SubmissionState } from '@workfort/proto';
import { validLink } from '../src/body';
import { COPY, SUBMISSION, valueWords, words } from '../src/copy';
import { readAddresses, showAddress, showAddresses } from '../src/format';
import { parsePlace, place, placeHref } from '../src/route';

const sources = import.meta.glob<string>('../src/**/*.{ts,tsx}', { eager: true, query: '?raw', import: 'default' });

describe('the copy', () => {
  it('is word for word what the Lead wrote', () => {
    const all = (o: object): string[] => Object.values(o).flatMap((v) => (typeof v === 'string' ? [v] : all(v)));
    expect([...new Set([...all(COPY), ...all(SUBMISSION)])].sort()).toEqual(
      [
        ...['Uplink', 'Inbox', 'Sent', 'Drafts', 'Review', 'Archive', 'Trash', 'Quarantine', 'Settings', 'Compose', 'Search this mailbox', 'Mailbox'],
        ...['Sensitive', 'Agent', 'No mailboxes available.', 'No messages here.', 'No matching messages.', 'No drafts yet.'],
        ...['No drafts waiting for review.', 'No quarantined messages.', 'Mark read', 'Mark unread', 'Star', 'Unstar', 'Move to trash', 'Move to inbox'],
        ...['Reply', 'Attachments', 'Download', 'Attachment removed', 'Opens outside WorkFort', 'Shown as plain text for safety.'],
        ...['Download link expired.', 'Get new link', 'Sender checks', 'From', 'To', 'Cc', 'Bcc', 'Reply-To', 'Subject', 'Message', 'Save draft'],
        ...['Add file', 'Remove', 'Request review', 'Send message', 'Approve and send', 'Delete draft', 'Confirm send'],
        ...['Check the sender, recipients, message, and files before sending.', 'Send this exact message', 'Confirm and send', 'Cancel'],
        ...['Drafted by agent', 'This draft changed. Reload to review the latest version.', 'Reload', 'Queued', 'Sending', 'Checking status'],
        ...['Canceled before send', 'Accepted', 'Delayed', 'Partially delivered', 'Partially failed', 'Delivered', 'Failed', 'Received', 'Reason'],
        ...['Size', 'Claimed recipients', 'Expires', 'Actions', 'Reprocess', 'Discard', 'Message routed.', 'Still unroutable.', 'Message rejected.'],
        ...['Providers', 'Domains', 'Senders', 'Mailboxes', 'Suppressions', 'Add provider', 'Add domain', 'Verify outbound', 'Verify inbound'],
        ...['Add sender', 'Add mailbox', 'Add suppression', 'Save', 'Delete', 'Enter a secret reference name, never a raw key.'],
        ...['Sending is paused until quota resets.', 'Unable to load right now. Try again.', 'You do not have access to this action.', 'Reconnecting...'],
      ].sort(),
    );
  });

  it('has a name for every state, and none for one that is new', () => {
    const states = Object.values(SubmissionState).filter((v): v is SubmissionState => typeof v === 'number' && v !== 0);
    expect(states.filter((s) => !SUBMISSION[s])).toEqual([]);
    expect(valueWords(QuarantineReasonSchema, QuarantineReason.ENVELOPE_UNPROVEN)).toBe('Envelope unproven');
    expect(valueWords(QuarantineReasonSchema, 99)).toBe('—');
    expect(words('credential_ref')).toBe('Credential ref');
  });

  it('is nowhere else in the source', () => {
    for (const [file, source] of Object.entries(sources)) {
      if (file.endsWith('/copy.ts')) continue;
      // Words between tags, or in an attribute that people see or hear.
      const code = source.replace(/\/\*[\s\S]*?\*\/|\/\/.*$/gm, '');
      expect(code.match(/<\/?[a-z][\w-]*[^<>={}]*>\s*[A-Za-z][^<>{}();=]*<\//g) ?? [], file).toEqual([]);
      expect(code.match(/\b(?:label|title|placeholder|helper|aria-label|empty|action)="[^"]*"/g) ?? [], file).toEqual([]);
    }
  });
});

it('has no way to make markup of mail', () => {
  for (const [file, source] of Object.entries(sources)) {
    expect(source, file).not.toMatch(/innerHTML|outerHTML|insertAdjacentHTML|srcdoc|<iframe|DOMParser|document\.write|createContextualFragment|<img/);
  }
});

describe('links', () => {
  it.each(['https://example.com', 'http://example.com:8080/a?b=c#d', 'https://example.com/@user', 'mailto:ann@example.org?subject=Hi'])('allow %s', (href) => {
    expect(validLink(href)).toBe(true);
  });
  it.each([
    '',
    'javascript:alert(1)',
    'JavaScript:alert(1)',
    'data:text/html,x',
    'vbscript:x',
    'file:///etc/passwd',
    'blob:https://example.com/1',
    '//example.com/',
    '/v1/mailboxes',
    'https:example.com',
    'https:///example.com',
    'https://user:pass@example.com/',
    'https://example.com\\@evil.example/',
    'https://exa mple.com/',
    'https://ex\u00e4mple.com/',
    ' https://example.com/',
    'mailto:',
  ])('refuse %s', (href) => {
    expect(validLink(href)).toBe(false);
  });
});

describe('addresses', () => {
  it('can be read back', () => {
    const list = [
      { address: 'ann@example.org', displayName: 'Ann Example' },
      { address: 'bo@example.net', displayName: '' },
      { address: 'cy@example.net', displayName: 'Cy "the \\ man", Jr.; <x>' },
    ];
    expect(readAddresses(showAddresses(list))).toEqual(list);
    expect(readAddresses(' a@example.org ;\nb@example.org,, ')).toEqual(['a@example.org', 'b@example.org'].map((address) => ({ address, displayName: '' })));
  });
  it('always show the address, in its own order', () => {
    expect(showAddress({ address: 'evil@example.org', displayName: 'bank\u202e@example.com' })).toBe('bank@example.com <evil@example.org>');
  });
});

describe('places', () => {
  it.each([
    place('inbox', { mailbox: 'mbx/1' }),
    place('trash', { mailbox: 'mbx_1', item: 'dlv 1' }),
    place('drafts', { mailbox: 'mbx_1', item: 'new', reply: 'dlv_1' }),
    place('settings', { tab: 'senders' }),
    place('quarantine'),
  ])('have an address: %o', (p) => {
    expect(parsePlace(placeHref('home', p))).toEqual(p);
    expect(parsePlace(placeHref(undefined, p))).toEqual(p);
  });
  it('are the inbox when unknown', () => {
    for (const route of [undefined, '', '/uplink', '/uplink/other', '/uplink/%E0%A4%A/inbox', '/uplink/mailboxes/%E0%A4%A/inbox', '/chat/inbox']) expect(parsePlace(route)).toEqual(place('inbox'));
  });
});
