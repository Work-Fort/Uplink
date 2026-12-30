// SPDX-License-Identifier: Apache-2.0
// Every word that people see. Uplink's Lead writes them: don't add or change one
// here on your own.
import {
  AgentSendAuthorizationState,
  AgentSendLimitMode,
  AgentSendRecipientMode,
  DomainVerificationStatus,
  DraftStatus,
  InboxImportMode,
  InboxImportReaderKind,
  MailAuthResult,
  MailboxClass,
  ProviderAdapterKind,
  ProviderCapability,
  QuarantineReason,
  SubmissionFailureReason,
  SubmissionRecipientState,
  SubmissionState,
  SuppressionReason,
  ThrottleState,
} from '@workfort/proto';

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
  moreActions: 'More actions',
  moreViews: 'More views',
  moreSettings: 'More settings',
  back: 'Back',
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
  unread: 'Unread',
  starred: 'Starred',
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
    sending: 'Agent sending',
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

  name: 'Name',
  provider: 'Provider',
  secretRef: 'Secret reference',
  enabled: 'Enabled',
  dailyLimit: 'Daily limit',
  monthlyLimit: 'Monthly limit',
  hourlyLimit: 'Hourly limit',
  capabilities: 'Capabilities',
  domain: 'Domain',
  sendingProvider: 'Sending provider',
  receivingProvider: 'Receiving provider',
  sendingStatus: 'Sending status',
  receivingStatus: 'Receiving status',
  envelopeCheck: 'Envelope check',
  dnsRecords: 'DNS records',
  type: 'Type',
  host: 'Host',
  value: 'Value',
  priority: 'Priority',
  status: 'Status',
  allStatuses: 'All statuses',
  lastChecked: 'Last checked',
  address: 'Address',
  displayName: 'Display name',
  verified: 'Verified',
  addresses: 'Addresses',
  assignedAgent: 'Assigned agent',
  maxRecipients: 'Max recipients',
  allowedRecipients: 'Allowed recipients',
  allowedDomains: 'Allowed domains',
  added: 'Added',
  date: 'Date',
  recipients: 'Recipients',
  updated: 'Updated',
  yes: 'Yes',
  no: 'No',
  unlimited: 'Unlimited',
  none: 'None',

  emptySending: 'No agent sending rules yet. Agents only write drafts by default.',
  allowSending: 'Allow agent sending',
  sender: 'Sender',
  sendingLimits: 'Sending limits',
  approvedAddresses: 'Approved addresses',
  maxPerMessage: 'Max per message',
  authorizedBy: 'Authorized by',
  revokedBy: 'Revoked by',
  unrestricted: 'Unrestricted sending lets this agent email without review or limits. You can revoke it anytime.',
  addressHelp: 'One email address per line. Addresses are saved in lowercase.',
  saveRule: 'Save rule',
  revokeRule: 'Revoke rule',
  clearLimit: 'Clear limit',
  revokeTitle: 'Revoke agent sending',
  revokeBody: 'This agent will return to drafts only, and queued messages under this rule will not send.',
  revoke: 'Revoke',
  sentThisHour: 'Sent this hour',
  sentToday: 'Sent today',
  underRule: 'Sent under agent rule',
  approvedByHuman: 'Approved by human',

  inboxImport: 'Inbox import',
  importingInto: 'Importing into',
  importTargetMailbox: 'Destination mailbox',
  importMode: 'Messages to import',
  importModeNewOnly: 'New messages only',
  importModeIncludeExisting: 'Existing and new messages',
  importReview: 'Review import',
  importStart: 'Start import',
  importStop: 'Stop import',
  importStopConfirm: 'Stop importing mail from this account? Already imported messages stay in the mailbox.',
  importSource: 'Source account',
  importFolder: 'Folder',
  importReaders: 'Who can read this mailbox',
  importReadersNone: 'No current readers.',
  importReadersMore: 'Show more',
  importScopeNotice:
    'All mail in this inbox — including forwards, aliases, and Bcc messages — goes to this mailbox only. Anyone who can read this mailbox now or later can see imported mail. Importing does not verify domains or grant sending permission.',
  importReplaceNewOnlyNotice:
    'Replacing an active import with new messages only skips mail not yet imported under the previous setting. Those messages stay untouched at your mail provider.',
  importConsentCheck: 'I understand who can read this mailbox and want to import this entire inbox into it',
  importStale: 'Access or account details changed since this preview. Refresh to review the latest details.',
  importRefresh: 'Refresh preview',
  importedBadge: 'Imported',
  importedFrom: 'Imported from',
  readerKindUser: 'Person',
  readerKindAgent: 'Agent',
  readerKindGroup: 'Group',
  readerKindTeam: 'Team',
  readerKindEveryone: 'Everyone',

  unavailable: 'Unable to load right now. Try again.',
  denied: 'You do not have access to this action.',
  reconnecting: 'Reconnecting...',
} as const;

/** What the values of the contract are called. One that a newer service adds has no name. */
type Names<E extends number> = Partial<Record<E, string>>;

export const SUBMISSION: Names<SubmissionState> = {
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

export const RECIPIENT: Names<SubmissionRecipientState> = {
  [SubmissionRecipientState.QUEUED]: 'Queued',
  [SubmissionRecipientState.ACCEPTED]: 'Accepted',
  [SubmissionRecipientState.DELIVERED]: 'Delivered',
  [SubmissionRecipientState.DEFERRED]: 'Delayed',
  [SubmissionRecipientState.BOUNCED]: 'Bounced',
  [SubmissionRecipientState.COMPLAINED]: 'Spam complaint',
  [SubmissionRecipientState.SUPPRESSED]: 'Suppressed',
  [SubmissionRecipientState.FAILED_PERMANENT]: 'Failed',
};

export const DRAFT: Names<DraftStatus> = {
  [DraftStatus.EDITING]: 'Editing',
  [DraftStatus.PENDING_REVIEW]: 'Waiting for review',
  [DraftStatus.SUBMITTED]: 'Submitted',
};

export const CHECK: Names<MailAuthResult> = {
  [MailAuthResult.NONE]: 'None',
  [MailAuthResult.PASS]: 'Pass',
  [MailAuthResult.FAIL]: 'Fail',
  [MailAuthResult.SOFT_FAIL]: 'Soft fail',
  [MailAuthResult.NEUTRAL]: 'Neutral',
  [MailAuthResult.TEMP_ERROR]: 'Temporary error',
  [MailAuthResult.PERM_ERROR]: 'Permanent error',
};

export const QUARANTINED: Names<QuarantineReason> = {
  [QuarantineReason.ENVELOPE_UNPROVEN]: 'Unverified routing',
  [QuarantineReason.UNKNOWN_RECIPIENT]: 'Unknown address',
  [QuarantineReason.AMBIGUOUS_DESTINATION]: 'Multiple destinations',
  [QuarantineReason.SIZE_OR_MIME_LIMIT]: 'Message too large',
};

export const ADAPTER: Names<ProviderAdapterKind> = {
  [ProviderAdapterKind.RESEND]: 'Resend',
  [ProviderAdapterKind.AMAZON_SES]: 'Amazon SES',
  [ProviderAdapterKind.CLOUDFLARE_EMAIL_WORKER]: 'Cloudflare Email Worker',
  [ProviderAdapterKind.IMAP_SMTP]: 'IMAP / SMTP',
  [ProviderAdapterKind.MAILGUN]: 'Mailgun',
};

export const CAPABILITY: Names<ProviderCapability> = {
  [ProviderCapability.SUBMIT]: 'Send',
  [ProviderCapability.INBOUND_WEBHOOK]: 'Receive',
  [ProviderCapability.DELIVERY_EVENTS]: 'Delivery updates',
  [ProviderCapability.DOMAIN_VERIFY]: 'Domain checks',
  [ProviderCapability.CHECKPOINT_PULL]: 'Mail sync',
};

export const VERIFICATION: Names<DomainVerificationStatus> = {
  [DomainVerificationStatus.UNVERIFIED]: 'Not verified',
  [DomainVerificationStatus.PENDING]: 'Pending',
  [DomainVerificationStatus.VERIFIED]: 'Verified',
  [DomainVerificationStatus.FAILED]: 'Failed',
  [DomainVerificationStatus.UNSUPPORTED]: 'Not supported',
};

export const SUPPRESSED: Names<SuppressionReason> = {
  [SuppressionReason.HARD_BOUNCE]: 'Bounced',
  [SuppressionReason.COMPLAINT]: 'Spam complaint',
  [SuppressionReason.MANUAL]: 'Added manually',
};

export const CLASS: Names<MailboxClass> = {
  [MailboxClass.HUMAN]: 'Human',
  [MailboxClass.AGENT]: 'Agent',
};

export const THROTTLE: Names<ThrottleState> = {
  [ThrottleState.OK]: 'Active',
  [ThrottleState.PROVIDER_THROTTLED]: 'Provider rate limit',
  [ThrottleState.MAILBOX_QUOTA_EXHAUSTED]: 'Mailbox limit reached',
  [ThrottleState.FORT_QUOTA_EXHAUSTED]: 'Fort limit reached',
};

export const SEND_TO: Names<AgentSendRecipientMode> = {
  [AgentSendRecipientMode.ALLOWLIST]: 'Only approved addresses (Recommended)',
  [AgentSendRecipientMode.ANY]: 'Any recipient',
};

export const SEND_LIMIT: Names<AgentSendLimitMode> = {
  [AgentSendLimitMode.LIMITED]: 'Set sending limits (Recommended)',
  [AgentSendLimitMode.UNLIMITED]: 'No Uplink limit',
};

export const AUTHORIZATION: Names<AgentSendAuthorizationState> = {
  [AgentSendAuthorizationState.ACTIVE]: 'Active',
  [AgentSendAuthorizationState.REVOKED]: 'Revoked',
};

export const IMPORT_MODE: Names<InboxImportMode> = {
  [InboxImportMode.NEW_ONLY]: COPY.importModeNewOnly,
  [InboxImportMode.INCLUDE_EXISTING]: COPY.importModeIncludeExisting,
};

export const READER: Names<InboxImportReaderKind> = {
  [InboxImportReaderKind.USER]: COPY.readerKindUser,
  [InboxImportReaderKind.AGENT]: COPY.readerKindAgent,
  [InboxImportReaderKind.GROUP]: COPY.readerKindGroup,
  [InboxImportReaderKind.TEAM]: COPY.readerKindTeam,
  [InboxImportReaderKind.EVERYONE]: COPY.readerKindEveryone,
};

/** Only the reasons that the Lead has written words for. */
export const FAILURE: Names<SubmissionFailureReason> = {
  [SubmissionFailureReason.AUTHORIZATION_REVOKED]: 'Rule changed or revoked',
};

/** Shown for what isn't known or isn't there. */
export const NONE = '—';

export const named = <E extends number>(names: Names<E>, value: E): string => names[value] ?? NONE;

/** The label of a field that the service says is wrong, by its name in the contract. */
export const FIELDS: Record<string, string> = {
  sender_identity_id: COPY.from,
  to: COPY.to,
  cc: COPY.cc,
  bcc: COPY.bcc,
  reply_to: COPY.replyTo,
  reply_to_address: COPY.replyTo,
  subject: COPY.subject,
  body_text: COPY.message,
  name: COPY.name,
  adapter_kind: COPY.provider,
  credential_ref: COPY.secretRef,
  domain: COPY.domain,
  domain_id: COPY.domain,
  outbound_connection_id: COPY.sendingProvider,
  inbound_connection_id: COPY.receivingProvider,
  address: COPY.address,
  addresses: COPY.addresses,
  display_name: COPY.displayName,
  mailbox_id: COPY.mailbox,
  import_mode: COPY.importMode,
  assigned_agent_id: COPY.assignedAgent,
  expires_at: COPY.expires,
  agent_id: COPY.agent,
  recipients: COPY.recipients,
  limits: COPY.sendingLimits,
};
