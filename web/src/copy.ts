// SPDX-License-Identifier: Apache-2.0
// Every word that people see. Uplink's Lead writes them: don't add or change one
// here on your own. What has no words yet is named after the contract, below.
import type { DescEnum } from '@bufbuild/protobuf';
import { SubmissionState } from '@workfort/proto';

export const COPY = {
  app: 'Uplink',
  nav: {
    inbox: 'Inbox',
    sent: 'Sent',
    drafts: 'Drafts',
    review: 'Review',
    archive: 'Archive',
    trash: 'Trash',
    quarantine: 'Quarantine',
    settings: 'Settings',
  },
  compose: 'Compose',
  search: 'Search this mailbox',
  mailbox: 'Mailbox',
  sensitive: 'Sensitive',
  agent: 'Agent',

  noMailboxes: 'No mailboxes available.',
  emptyFolder: 'No messages here.',
  emptySearch: 'No matching messages.',
  emptyDrafts: 'No drafts yet.',
  emptyReview: 'No drafts waiting for review.',
  emptyQuarantine: 'No quarantined messages.',

  markRead: 'Mark read',
  markUnread: 'Mark unread',
  star: 'Star',
  unstar: 'Unstar',
  archive: 'Archive',
  toTrash: 'Move to trash',
  toInbox: 'Move to inbox',
  reply: 'Reply',
  attachments: 'Attachments',
  download: 'Download',
  removed: 'Attachment removed',
  opensOutside: 'Opens outside WorkFort',
  plainText: 'Shown as plain text for safety.',
  linkExpired: 'Download link expired.',
  newLink: 'Get new link',
  senderChecks: 'Sender checks',

  from: 'From',
  to: 'To',
  cc: 'Cc',
  bcc: 'Bcc',
  replyTo: 'Reply-To',
  subject: 'Subject',
  message: 'Message',
  saveDraft: 'Save draft',
  addFile: 'Add file',
  remove: 'Remove',
  requestReview: 'Request review',
  send: 'Send message',
  approve: 'Approve and send',
  deleteDraft: 'Delete draft',
  confirmTitle: 'Confirm send',
  confirmBody: 'Check the sender, recipients, message, and files before sending.',
  confirmCheck: 'Send this exact message',
  confirmSend: 'Confirm and send',
  cancel: 'Cancel',
  byAgent: 'Drafted by agent',
  stale: 'This draft changed. Reload to review the latest version.',
  reload: 'Reload',

  received: 'Received',
  reason: 'Reason',
  size: 'Size',
  claimed: 'Claimed recipients',
  expires: 'Expires',
  actions: 'Actions',
  reprocess: 'Reprocess',
  discard: 'Discard',
  routed: 'Message routed.',
  unroutable: 'Still unroutable.',
  rejected: 'Message rejected.',

  tabs: {
    providers: 'Providers',
    domains: 'Domains',
    senders: 'Senders',
    mailboxes: 'Mailboxes',
    suppressions: 'Suppressions',
  },
  addProvider: 'Add provider',
  addDomain: 'Add domain',
  verifyOutbound: 'Verify outbound',
  verifyInbound: 'Verify inbound',
  addSender: 'Add sender',
  addMailbox: 'Add mailbox',
  addSuppression: 'Add suppression',
  save: 'Save',
  delete: 'Delete',
  secretHelp: 'Enter a secret reference name, never a raw key.',
  quota: 'Sending is paused until quota resets.',

  unavailable: 'Unable to load right now. Try again.',
  denied: 'You do not have access to this action.',
  reconnecting: 'Reconnecting...',
} as const;

/** What a submission's state is called. One that a newer service may add has no name. */
export const SUBMISSION: Partial<Record<SubmissionState, string>> = {
  [SubmissionState.QUEUED]: 'Queued',
  [SubmissionState.DISPATCHING]: 'Sending',
  [SubmissionState.AMBIGUOUS_RECONCILING]: 'Checking status',
  [SubmissionState.REVOKED_BEFORE_DISPATCH]: 'Canceled before send',
  [SubmissionState.ACCEPTED]: 'Accepted',
  [SubmissionState.DEFERRED]: 'Delayed',
  [SubmissionState.PARTIALLY_DELIVERED]: 'Partially delivered',
  [SubmissionState.PARTIALLY_FAILED]: 'Partially failed',
  [SubmissionState.DELIVERED]: 'Delivered',
  [SubmissionState.FAILED_PERMANENT]: 'Failed',
};

/** Shown for what isn't known or isn't there. */
export const NONE = '—';

/** A name of the contract as words: `credential_ref` is "Credential ref". */
export function words(name: string): string {
  const plain = name.replace(/_/g, ' ').trim().toLowerCase();
  return plain.charAt(0).toUpperCase() + plain.slice(1);
}

/** A value of an enum as words, without the prefix that all its names have. */
export function valueWords(of: DescEnum, value: number): string {
  const name = value === 0 ? undefined : of.value[value]?.name;
  return name ? words(name.slice(of.sharedPrefix?.length ?? 0)) : NONE;
}
