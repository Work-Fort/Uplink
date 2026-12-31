// SPDX-License-Identifier: Apache-2.0
import { describe, expect, it } from 'vitest';
import * as proto from '@workfort/proto';
import { validLink } from '../src/body';
import * as copy from '../src/copy';
import { COPY, named, SUBMISSION } from '../src/copy';
import { canonicalList, count, readAddresses, showAddress, showAddresses } from '../src/format';
import { parsePlace, place, placeHref } from '../src/route';

const sources = import.meta.glob<string>('../src/**/*.{ts,tsx}', { eager: true, query: '?raw', import: 'default' });

describe('the copy', () => {
  it('is word for word what the Lead wrote', () => {
    const all = (o: object): string[] => Object.values(o).flatMap((v) => (typeof v === 'string' ? [v] : all(v)));
    const { COPY: _, SUBMISSION: __, FIELDS: ___, ...rest } = copy;
    const others = Object.values(rest).filter((v) => typeof v === 'object');
    expect([...new Set([...all(COPY), ...all(SUBMISSION), ...others.flatMap(all)])].sort()).toEqual(
      [
        ...['Uplink', 'Inbox', 'Sent', 'Drafts', 'Review', 'Archive', 'Trash', 'Quarantine', 'Settings', 'Compose', 'Search this mailbox', 'Mailbox'],
        ...['Sensitive', 'Agent', 'No mailboxes available.', 'No messages here.', 'No matching messages.', 'No drafts yet.'],
        ...['No drafts waiting for review.', 'No quarantined messages.', 'Mark read', 'Mark unread', 'Star', 'Unstar', 'Move to trash', 'Move to inbox'],
        ...['Reply', 'Attachments', 'Download', 'Attachment removed', 'Opens outside WorkFort', 'Shown as plain text for safety.'],
        ...['Download link expired.', 'Get new link', 'Sender checks', 'From', 'To', 'Cc', 'Bcc', 'Reply-To', 'Subject', 'Message', 'Save draft'],
        ...['Add file', 'Remove', 'Request review', 'Send message', 'Approve and send', 'Delete draft', 'Cancel'],
        ...['Drafted by agent', 'This draft changed. Reload to review the latest version.', 'Reload', 'Queued', 'Sending', 'Checking status'],
        ...['Canceled before send', 'Accepted', 'Delayed', 'Partially delivered', 'Partially failed', 'Delivered', 'Failed', 'Received', 'Reason'],
        ...['Size', 'Claimed recipients', 'Expires', 'Actions', 'Reprocess', 'Discard', 'Message routed.', 'Still unroutable.', 'Message rejected.'],
        ...['Providers', 'Domains', 'Senders', 'Mailboxes', 'Suppressions', 'Add provider', 'Add domain', 'Verify outbound', 'Verify inbound'],
        ...['Add sender', 'Add mailbox', 'Add suppression', 'Save', 'Delete', 'Enter a secret reference name, never a raw key.'],
        ...['Sending is paused until quota resets.', 'Unable to load right now. Try again.', 'You do not have access to this action.', 'Reconnecting...'],
        // #uplink#200, #workfort-design#158
        ...['All', 'Close', 'Attach', 'Show more', 'Menu'],
        // #workfort-design#238
        ...['Others', 'Find a mailbox'],
        // #uplink#217
        ...['Important and unread', 'Everything else', 'Mark important', 'Mark not important'],
        // #uplink#37
        ...['Name', 'Provider', 'Secret reference', 'Enabled', 'Daily limit', 'Monthly limit', 'Capabilities', 'Domain', 'Sending provider'],
        ...['Receiving provider', 'Sending status', 'Receiving status', 'Envelope check', 'DNS records', 'Type', 'Host', 'Value', 'Priority', 'Status'],
        ...['Last checked', 'Address', 'Display name', 'Verified', 'Addresses', 'Assigned agent', 'Hourly limit', 'Max recipients', 'Allowed recipients'],
        ...['Allowed domains', 'Added', 'Date', 'Recipients', 'Updated', 'Yes', 'No', 'Unlimited', 'None', 'Resend', 'Amazon SES'],
        ...['Cloudflare Email Worker', 'IMAP / SMTP', 'Mailgun', 'Send', 'Receive', 'Delivery updates', 'Domain checks', 'Mail sync', 'Not verified'],
        ...['Pending', 'Not supported', 'Unverified routing', 'Unknown address', 'Multiple destinations', 'Message too large', 'Bounced'],
        ...['Spam complaint', 'Added manually', 'Human', 'Editing', 'Waiting for review', 'Submitted', 'Pass', 'Fail', 'Soft fail', 'Neutral'],
        ...['Temporary error', 'Permanent error', 'Suppressed', 'Active', 'Provider rate limit', 'Mailbox limit reached', 'Fort limit reached'],
        // Agent sending
        ...['Agent sending', 'No agent sending rules yet. Agents only write drafts by default.', 'Allow agent sending', 'Sender', 'Sending limits'],
        ...['Approved addresses', 'Max per message', 'Authorized by', 'Revoked by', 'Only approved addresses (Recommended)', 'Any recipient'],
        ...['Set sending limits (Recommended)', 'No Uplink limit'],
        ...['Unrestricted sending lets this agent email without review or limits. You can revoke it anytime.'],
        ...['One email address per line. Addresses are saved in lowercase.', 'Save rule', 'Revoke rule', 'Clear limit', 'Revoke agent sending'],
        ...['This agent will return to drafts only, and queued messages under this rule will not send.', 'Revoke', 'Revoked'],
        ...['Sent under agent rule', 'Approved by human', 'Rule changed or revoked', 'Sent this hour', 'Sent today', 'Sent this month'],
        // Inbox import
        ...['Inbox import', 'Importing into', 'Destination mailbox', 'Messages to import', 'New messages only', 'Existing and new messages'],
        ...['Start import', 'Stop import', 'Source account', 'Folder', 'Imported', 'Imported from'],
        ...['Stop importing mail from this account? Already imported messages stay in the mailbox.'],
        'All mail in this inbox goes to the selected mailbox. Anyone who can read that mailbox can see it.',
        // Quarantine
        ...['View', 'Release to mailbox', 'Release quarantined message', 'Message released.'],
        // #workfort-design#416
        'Optional Uplink send cap. Leave blank for no Uplink limit.',
        // #workfort-design#82
        ...['Bold', 'Italic', 'Underline', 'Bulleted list', 'Numbered list', 'Insert link', 'Link address', 'Clear formatting', 'Formatting'],
        // Rows of at most four controls
        ...['More actions', 'More views', 'More settings', 'All statuses', 'Back', 'Unread', 'Starred'],
      ].sort(),
    );
  });

  it('has a name for every state, and none for one that is new', () => {
    for (const [names, of] of [
      [copy.SUBMISSION, proto.SubmissionState],
      [copy.RECIPIENT, proto.SubmissionRecipientState],
      [copy.DRAFT, proto.DraftStatus],
      [copy.CHECK, proto.MailAuthResult],
      [copy.QUARANTINED, proto.QuarantineReason],
      [copy.ADAPTER, proto.ProviderAdapterKind],
      [copy.CAPABILITY, proto.ProviderCapability],
      [copy.VERIFICATION, proto.DomainVerificationStatus],
      [copy.SUPPRESSED, proto.SuppressionReason],
      [copy.CLASS, proto.MailboxClass],
      [copy.THROTTLE, proto.ThrottleState],
      [copy.AUTHORIZATION, proto.AgentSendAuthorizationState],
      [copy.IMPORT_MODE, proto.InboxImportMode],
    ] as [Record<number, string>, object][]) {
      const values = Object.values(of).filter((v) => typeof v === 'number' && v !== 0);
      expect(Object.keys(names).map(Number)).toEqual(values);
    }
    const known = (of: object) => Object.values(of).filter((v) => typeof v === 'number' && v !== 0).sort();
    expect(Object.keys(copy.SEND_TO).map(Number).sort()).toEqual(known(proto.AgentSendRecipientMode));
    expect(Object.keys(copy.SEND_LIMIT).map(Number).sort()).toEqual(known(proto.AgentSendLimitMode));
    expect(named(SUBMISSION, 99 as proto.SubmissionState)).toBe('—');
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

it('usage numbers format with commas', () => {
  expect([0n, 40n, 1000n, 2400n, 1234567n].map(count)).toEqual(['0', '40', '1,000', '2,400', '1,234,567']);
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
  it('are kept in lower case, each once, and only ASCII letters change', () => {
    expect(canonicalList(' Ann@Example.ORG\nann@example.org\n\nbo@example.net ')).toEqual(['ann@example.org', 'bo@example.net']);
    expect(canonicalList('\u212aim@example.org')).toEqual(['\u212aim@example.org']); // the Kelvin sign isn't a k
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
    place('settings', { tab: 'sending' }),
    place('quarantine'),
    place('quarantine', { item: 'qua 1' }),
  ])('have an address: %o', (p) => {
    expect(parsePlace(placeHref('home', p))).toEqual(p);
    expect(parsePlace(placeHref(undefined, p))).toEqual(p);
  });
  it('are the inbox when unknown', () => {
    for (const route of [undefined, '', '/uplink', '/uplink/other', '/uplink/%E0%A4%A/inbox', '/uplink/mailboxes/%E0%A4%A/inbox', '/chat/inbox']) expect(parsePlace(route)).toEqual(place('inbox'));
  });
});
