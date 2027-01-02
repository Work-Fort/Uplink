// SPDX-License-Identifier: Apache-2.0
import { create, type DescMessage, type MessageInitShape, type MessageShape } from '@bufbuild/protobuf';
import {
  AgentSendAuthorizationSchema,
  AgentSendAuthorizationUsageSchema,
  AttachmentDownloadLinkSchema,
  CreateAgentSendAuthorizationRequestSchema,
  CreateDomainRequestSchema,
  CreateDraftAttachmentUploadIntentRequestSchema,
  CreateDraftRequestSchema,
  CreateMailboxRequestSchema,
  CreateProviderConnectionRequestSchema,
  CreateSenderIdentityRequestSchema,
  CreateSuppressionRequestSchema,
  DeliveryFolderSchema,
  DeliverySchema,
  DiscardQuarantinedRequestSchema,
  DomainSchema,
  DraftAttachmentUploadIntentSchema,
  DraftSchema,
  DraftStatusSchema,
  FinalizeDraftAttachmentRequestSchema,
  fromWireJson,
  GetInboxImportResponseSchema,
  InboxImportBindingSchema,
  ListAgentSendAuthorizationsResponseSchema,
  ListDeliveriesResponseSchema,
  ListDomainsResponseSchema,
  ListDraftsResponseSchema,
  ListMailboxesResponseSchema,
  ListMailboxEventsResponseSchema,
  ListProviderConnectionsResponseSchema,
  ListQuarantinedItemsResponseSchema,
  ListSenderIdentitiesResponseSchema,
  ListSubmissionsResponseSchema,
  ListSuppressionsResponseSchema,
  MailboxQuotaStatusSchema,
  MailboxSchema,
  ProblemSchema,
  ProviderConnectionSchema,
  ProviderQuotaStatusSchema,
  QuarantinedMessageSchema,
  ReprocessQuarantinedRequestSchema,
  ReprocessQuarantinedResponseSchema,
  RequestDraftReviewRequestSchema,
  RevokeAgentSendAuthorizationRequestSchema,
  RevokeInboxImportRequestSchema,
  SenderIdentitySchema,
  SetInboxImportRequestSchema,
  UplinkSubmissionSchema as SubmissionSchema,
  UplinkUserPreferencesSchema as UserPreferencesSchema,
  SubmissionStateSchema,
  SubmitDraftRequestSchema,
  SuppressionEntrySchema,
  toWireJson,
  UpdateAgentSendAuthorizationRequestSchema,
  UpdateDeliveryRequestSchema,
  UpdateDomainRequestSchema,
  UpdateDraftRequestSchema,
  UpdateMailboxRequestSchema,
  UpdateProviderConnectionRequestSchema,
  UpdateSenderIdentityRequestSchema,
  UpdateUserPreferencesRequestSchema,
  VerifyDomainRequestSchema,
  type AgentSendAuthorization,
  type AttachmentDownloadLink,
  type DeliveryFolder,
  type DeliverySummary,
  type Domain,
  type Draft,
  type DraftStatus,
  type Mailbox,
  type MailDirection,
  type PriorityInboxSection,
  type ProviderConnection,
  type QuarantinedItem,
  type SenderIdentity,
  type UplinkSubmission as Submission,
  type SubmissionState,
  type SuppressionEntry,
} from '@workfort/proto';

/** An answer that isn't the one asked for. Its status is 0 when none came at all. */
export class APIError extends Error {
  constructor(
    readonly status: number,
    message: string,
    readonly code = '',
    /** What the service calls the field of the request that is wrong, or "". */
    readonly field = '',
  ) {
    super(message);
    this.name = 'APIError';
  }

  /** The service said nothing about the question, so what it said before may still hold. */
  get unreachable(): boolean {
    return this.status === 0 || this.status === 401 || this.status >= 500;
  }
}

export interface PageRequest {
  token: string;
  size: number;
}

export interface Page<T> {
  items: T[];
  next: string;
}

/** The revision and content that a person was shown. */
export type Shown = Pick<Draft, 'id' | 'mailboxId' | 'revision' | 'snapshotHash'>;
/** What a person writes in a draft. */
export type DraftContent = MessageInitShape<typeof CreateDraftRequestSchema>;

/** Longer than answers take; a request that hangs is a lost connection. */
const TIMEOUT = 30_000;

export type Client = ReturnType<typeof createClient>;

/** Storage links are https, whatever else an answer says. */
function storageURL(value: string): string {
  let url: URL | undefined;
  try {
    url = new URL(value);
  } catch {
    // Refused below.
  }
  if (url?.protocol !== 'https:' || url.username || url.password) throw new APIError(502, 'the link is not one of storage');
  return value;
}

async function sha256(file: Blob): Promise<string> {
  const sum = await crypto.subtle.digest('SHA-256', await file.arrayBuffer());
  return [...new Uint8Array(sum)].map((b) => b.toString(16).padStart(2, '0')).join('');
}

export function createClient(apiBase: string) {
  const base = `${apiBase.replace(/\/+$/, '')}/v1`;

  async function call(method: string, path: string, body?: unknown, signal?: AbortSignal): Promise<unknown> {
    let response: Response;
    let text: string;
    try {
      const limit = AbortSignal.timeout(TIMEOUT);
      response = await fetch(base + path, {
        method,
        headers: { Accept: 'application/json', ...(body === undefined ? {} : { 'Content-Type': 'application/json' }) },
        body: body === undefined ? undefined : JSON.stringify(body),
        credentials: 'same-origin', // Scope's proxy signs the user in
        cache: 'no-store',
        signal: signal ? AbortSignal.any([signal, limit]) : limit,
      });
      text = await response.text();
    } catch (err) {
      throw new APIError(0, err instanceof Error ? err.message : 'no answer');
    }
    let answer: unknown;
    if (text || !response.ok) {
      try {
        answer = JSON.parse(text);
      } catch {
        throw new APIError(response.ok ? 502 : response.status, 'the answer is not JSON');
      }
    }
    if (!response.ok) {
      try {
        const p = fromWireJson(ProblemSchema, answer as never);
        throw new APIError(response.status, p.errors[0]?.message || p.detail, p.code, p.errors[0]?.location ?? '');
      } catch (err) {
        if (err instanceof APIError) throw err;
        throw new APIError(response.status, ''); // not from Uplink, but from a proxy before it
      }
    }
    return answer;
  }

  const read = <D extends DescMessage>(schema: D, answer: unknown): MessageShape<D> => fromWireJson(schema, answer as never);
  const ask = async <D extends DescMessage>(schema: D, path: string, signal?: AbortSignal) =>
    read(schema, await call('GET', path, undefined, signal));
  async function tell<In extends DescMessage, Out extends DescMessage>(
    method: string,
    path: string,
    input: In,
    body: MessageInitShape<In>,
    output: Out,
    signal?: AbortSignal,
  ): Promise<MessageShape<Out>> {
    return read(output, await call(method, path, toWireJson(input, create(input, body)), signal));
  }
  const id = encodeURIComponent;
  const query = (path: string, values: Record<string, string | undefined>) => {
    const q = new URLSearchParams();
    for (const [name, value] of Object.entries(values)) if (value) q.set(name, value);
    const text = q.toString();
    return text ? `${path}?${text}` : path;
  };
  const paged = (path: string, p: PageRequest, more: Record<string, string | undefined> = {}) =>
    query(path, { ...more, page_size: String(p.size), page_token: p.token });
  const at = (revision: bigint) => ({ expected_revision: String(revision) });
  const box = (mailbox: string) => `/mailboxes/${id(mailbox)}`;
  const one = (d: Pick<Draft, 'id' | 'mailboxId'>) => `${box(d.mailboxId)}/drafts/${id(d.id)}`;
  const rule = (a: Pick<AgentSendAuthorization, 'id' | 'mailboxId'>) => `${box(a.mailboxId)}/send-authorizations/${id(a.id)}`;
  const inbox = (connection: string) => `/providers/${id(connection)}/inbox-import`;
  const link = async (path: string): Promise<AttachmentDownloadLink> => {
    const l = read(AttachmentDownloadLinkSchema, await call('POST', `${path}/download-link`));
    storageURL(l.url);
    return l;
  };

  return {
    base,

    // What the person who is signed in set for their own view.
    preferences: (signal?: AbortSignal) => ask(UserPreferencesSchema, '/preferences', signal),
    /** Replaces what was folded before. */
    updatePreferences: (folded: readonly PriorityInboxSection[], signal?: AbortSignal) =>
      tell('PUT', '/preferences', UpdateUserPreferencesRequestSchema, { foldedPrioritySections: [...folded] }, UserPreferencesSchema, signal),

    // Mailboxes.
    mailboxes: async (p: PageRequest, signal?: AbortSignal): Promise<Page<Mailbox>> => {
      const m = await ask(ListMailboxesResponseSchema, paged('/mailboxes', p), signal);
      return { items: m.mailboxes, next: m.nextPageToken };
    },
    mailbox: (mailbox: string, signal?: AbortSignal) => ask(MailboxSchema, box(mailbox), signal),
    mailboxQuota: (mailbox: string, signal?: AbortSignal) => ask(MailboxQuotaStatusSchema, `${box(mailbox)}/quota`, signal),
    createMailbox: (m: MessageInitShape<typeof CreateMailboxRequestSchema>) => tell('POST', '/mailboxes', CreateMailboxRequestSchema, m, MailboxSchema),
    updateMailbox: (mailbox: string, m: MessageInitShape<typeof UpdateMailboxRequestSchema>) =>
      tell('PATCH', box(mailbox), UpdateMailboxRequestSchema, m, MailboxSchema),

    // What people let the agent of a mailbox send without a review.
    authorizations: async (mailbox: string, p: PageRequest, signal?: AbortSignal): Promise<Page<AgentSendAuthorization>> => {
      const m = await ask(ListAgentSendAuthorizationsResponseSchema, paged(`${box(mailbox)}/send-authorizations`, p), signal);
      return { items: m.authorizations, next: m.nextPageToken };
    },
    authorization: (a: AgentSendAuthorization, signal?: AbortSignal) => ask(AgentSendAuthorizationSchema, rule(a), signal),
    authorizationUsage: (a: AgentSendAuthorization, signal?: AbortSignal) => ask(AgentSendAuthorizationUsageSchema, `${rule(a)}/usage`, signal),
    createAuthorization: (mailbox: string, m: MessageInitShape<typeof CreateAgentSendAuthorizationRequestSchema>) =>
      tell('POST', `${box(mailbox)}/send-authorizations`, CreateAgentSendAuthorizationRequestSchema, m, AgentSendAuthorizationSchema),
    updateAuthorization: (a: AgentSendAuthorization, m: MessageInitShape<typeof UpdateAgentSendAuthorizationRequestSchema>) =>
      tell('PUT', rule(a), UpdateAgentSendAuthorizationRequestSchema, m, AgentSendAuthorizationSchema),
    revokeAuthorization: (a: AgentSendAuthorization) =>
      tell('POST', `${rule(a)}/revoke`, RevokeAgentSendAuthorizationRequestSchema, { expectedRevision: a.revision }, AgentSendAuthorizationSchema),

    // Deliveries.
    deliveries: async (
      mailbox: string,
      f: { folder: DeliveryFolder; q: string; unread?: boolean; starred?: boolean; important?: boolean },
      p: PageRequest,
      signal?: AbortSignal,
    ): Promise<Page<DeliverySummary>> => {
      const only = (asked?: boolean) => (asked ? 'true' : undefined);
      const filter = {
        folder: DeliveryFolderSchema.value[f.folder]!.name,
        q: f.q,
        unread_only: only(f.unread),
        starred_only: only(f.starred),
        important_only: only(f.important),
      };
      const m = await ask(ListDeliveriesResponseSchema, paged(`${box(mailbox)}/deliveries`, p, filter), signal);
      return { items: m.deliveries, next: m.nextPageToken };
    },
    delivery: (mailbox: string, delivery: string, signal?: AbortSignal) =>
      ask(DeliverySchema, `${box(mailbox)}/deliveries/${id(delivery)}`, signal),
    updateDelivery: (mailbox: string, delivery: string, m: MessageInitShape<typeof UpdateDeliveryRequestSchema>) =>
      tell('PATCH', `${box(mailbox)}/deliveries/${id(delivery)}`, UpdateDeliveryRequestSchema, m, DeliverySchema),
    deliveryLink: (mailbox: string, delivery: string, attachment: string) =>
      link(`${box(mailbox)}/deliveries/${id(delivery)}/attachments/${id(attachment)}`),

    // Drafts.
    drafts: async (mailbox: string, status: DraftStatus, p: PageRequest, signal?: AbortSignal): Promise<Page<Draft>> => {
      const m = await ask(ListDraftsResponseSchema, paged(`${box(mailbox)}/drafts`, p, { status: DraftStatusSchema.value[status]!.name }), signal);
      return { items: m.drafts, next: m.nextPageToken };
    },
    draft: (mailbox: string, draft: string, signal?: AbortSignal) => ask(DraftSchema, one({ mailboxId: mailbox, id: draft }), signal),
    createDraft: (mailbox: string, m: DraftContent) => tell('POST', `${box(mailbox)}/drafts`, CreateDraftRequestSchema, m, DraftSchema),
    updateDraft: (d: Shown, m: Omit<DraftContent, '$typeName' | '$unknown'>) =>
      tell('PUT', one(d), UpdateDraftRequestSchema, { ...m, expectedRevision: d.revision }, DraftSchema),
    deleteDraft: async (d: Shown): Promise<void> => void (await call('DELETE', query(one(d), at(d.revision)))),
    draftLink: (d: Shown, attachment: string) => link(`${one(d)}/attachments/${id(attachment)}`),
    /**
     * Adds a file: the bytes go straight to storage, without the user's sign-in.
     * Each file needs the revision that the one before it made.
     */
    async attach(d: Shown, file: File): Promise<Draft> {
      const intent = await tell(
        'POST',
        `${one(d)}/attachments/upload-intent`,
        CreateDraftAttachmentUploadIntentRequestSchema,
        {
          expectedRevision: d.revision,
          filename: file.name,
          mediaType: file.type || 'application/octet-stream',
          sizeBytes: BigInt(file.size),
          sha256: await sha256(file),
        },
        DraftAttachmentUploadIntentSchema,
      );
      let stored: Response;
      try {
        stored = await fetch(storageURL(intent.uploadUrl), { method: 'PUT', credentials: 'omit', headers: intent.requiredHeaders, body: file });
      } catch (err) {
        throw err instanceof APIError ? err : new APIError(0, 'the upload failed');
      }
      if (!stored.ok) throw new APIError(502, 'the upload failed');
      const done = `${one(d)}/attachments/${id(intent.attachmentId)}/finalize`;
      return tell('POST', done, FinalizeDraftAttachmentRequestSchema, { expectedRevision: d.revision }, DraftSchema);
    },
    detach: async (d: Shown, attachment: string): Promise<Draft> =>
      read(DraftSchema, await call('DELETE', query(`${one(d)}/attachments/${id(attachment)}`, at(d.revision)))),
    requestReview: (d: Shown) =>
      tell('POST', `${one(d)}/request-review`, RequestDraftReviewRequestSchema, { expectedRevision: d.revision, expectedSnapshotHash: d.snapshotHash }, DraftSchema),
    submit: (d: Shown, idempotencyKey: string) =>
      tell(
        'POST',
        `${one(d)}/submit`,
        SubmitDraftRequestSchema,
        { expectedRevision: d.revision, expectedSnapshotHash: d.snapshotHash, confirm: true, idempotencyKey },
        SubmissionSchema,
      ),

    // Submissions.
    submissions: async (mailbox: string, state: SubmissionState, p: PageRequest, signal?: AbortSignal): Promise<Page<Submission>> => {
      const filter = { state: state ? SubmissionStateSchema.value[state]!.name : undefined };
      const m = await ask(ListSubmissionsResponseSchema, paged(`${box(mailbox)}/submissions`, p, filter), signal);
      return { items: m.submissions, next: m.nextPageToken };
    },
    submission: (mailbox: string, submission: string, signal?: AbortSignal) =>
      ask(SubmissionSchema, `${box(mailbox)}/submissions/${id(submission)}`, signal),

    events: (mailbox: string, after: string, limit: number, signal?: AbortSignal) =>
      ask(ListMailboxEventsResponseSchema, query('/events', { mailbox_id: mailbox, after_cursor: after, limit: String(limit) }), signal),

    // Quarantine.
    quarantine: async (p: PageRequest, signal?: AbortSignal): Promise<Page<QuarantinedItem>> => {
      const m = await ask(ListQuarantinedItemsResponseSchema, paged('/quarantine', p), signal);
      return { items: m.items, next: m.nextPageToken };
    },
    quarantined: (item: string, signal?: AbortSignal) => ask(QuarantinedMessageSchema, `/quarantine/${id(item)}`, signal),
    discard: async (i: QuarantinedItem): Promise<void> =>
      void (await call(
        'POST',
        `/quarantine/${id(i.id)}/discard`,
        toWireJson(DiscardQuarantinedRequestSchema, create(DiscardQuarantinedRequestSchema, { expectedRevision: i.revision })),
      )),
    /** Routes it again or, with a mailbox, releases it into that one. */
    reprocess: async (i: QuarantinedItem, idempotencyKey: string, targetMailboxId = '') =>
      (
        await tell(
          'POST',
          `/quarantine/${id(i.id)}/reprocess`,
          ReprocessQuarantinedRequestSchema,
          { expectedRevision: i.revision, idempotencyKey, targetMailboxId },
          ReprocessQuarantinedResponseSchema,
        )
      ).outcome,

    // Settings.
    providers: async (p: PageRequest, signal?: AbortSignal): Promise<Page<ProviderConnection>> => {
      const m = await ask(ListProviderConnectionsResponseSchema, paged('/providers', p), signal);
      return { items: m.connections, next: m.nextPageToken };
    },
    providerQuota: (provider: string, signal?: AbortSignal) => ask(ProviderQuotaStatusSchema, `/providers/${id(provider)}/quota`, signal),
    createProvider: (m: MessageInitShape<typeof CreateProviderConnectionRequestSchema>) =>
      tell('POST', '/providers', CreateProviderConnectionRequestSchema, m, ProviderConnectionSchema),
    updateProvider: (provider: string, m: MessageInitShape<typeof UpdateProviderConnectionRequestSchema>) =>
      tell('PATCH', `/providers/${id(provider)}`, UpdateProviderConnectionRequestSchema, m, ProviderConnectionSchema),
    deleteProvider: (p: ProviderConnection) => call('DELETE', query(`/providers/${id(p.id)}`, at(p.revision))),

    // A whole inbox that goes to one mailbox.
    getInboxImport: (connectionId: string, signal?: AbortSignal) => ask(GetInboxImportResponseSchema, inbox(connectionId), signal),
    setInboxImport: (connectionId: string, m: MessageInitShape<typeof SetInboxImportRequestSchema>) =>
      tell('PUT', inbox(connectionId), SetInboxImportRequestSchema, m, InboxImportBindingSchema),
    revokeInboxImport: (connectionId: string, m: MessageInitShape<typeof RevokeInboxImportRequestSchema>) =>
      tell('POST', `${inbox(connectionId)}/revoke`, RevokeInboxImportRequestSchema, m, InboxImportBindingSchema),

    domains: async (p: PageRequest, signal?: AbortSignal): Promise<Page<Domain>> => {
      const m = await ask(ListDomainsResponseSchema, paged('/domains', p), signal);
      return { items: m.domains, next: m.nextPageToken };
    },
    createDomain: (m: MessageInitShape<typeof CreateDomainRequestSchema>) => tell('POST', '/domains', CreateDomainRequestSchema, m, DomainSchema),
    updateDomain: (domain: string, m: MessageInitShape<typeof UpdateDomainRequestSchema>) =>
      tell('PATCH', `/domains/${id(domain)}`, UpdateDomainRequestSchema, m, DomainSchema),
    verifyDomain: (d: Domain, direction: MailDirection) =>
      tell('POST', `/domains/${id(d.id)}/verify`, VerifyDomainRequestSchema, { direction, expectedRevision: d.revision }, DomainSchema),
    deleteDomain: (d: Domain) => call('DELETE', query(`/domains/${id(d.id)}`, at(d.revision))),

    /** With a mailbox, those that it can send from. */
    senders: async (mailbox: string, p: PageRequest, signal?: AbortSignal): Promise<Page<SenderIdentity>> => {
      const m = await ask(ListSenderIdentitiesResponseSchema, paged('/sender-identities', p, { mailbox_id: mailbox }), signal);
      return { items: m.senderIdentities, next: m.nextPageToken };
    },
    createSender: (m: MessageInitShape<typeof CreateSenderIdentityRequestSchema>) =>
      tell('POST', '/sender-identities', CreateSenderIdentityRequestSchema, m, SenderIdentitySchema),
    updateSender: (sender: string, m: MessageInitShape<typeof UpdateSenderIdentityRequestSchema>) =>
      tell('PATCH', `/sender-identities/${id(sender)}`, UpdateSenderIdentityRequestSchema, m, SenderIdentitySchema),
    deleteSender: (s: SenderIdentity) => call('DELETE', query(`/sender-identities/${id(s.id)}`, at(s.revision))),

    suppressions: async (address: string, p: PageRequest, signal?: AbortSignal): Promise<Page<SuppressionEntry>> => {
      const m = await ask(ListSuppressionsResponseSchema, paged('/suppressions', p, { address }), signal);
      return { items: m.suppressions, next: m.nextPageToken };
    },
    createSuppression: (m: MessageInitShape<typeof CreateSuppressionRequestSchema>) =>
      tell('POST', '/suppressions', CreateSuppressionRequestSchema, m, SuppressionEntrySchema),
    deleteSuppression: (s: SuppressionEntry) => call('DELETE', `/suppressions/${id(s.id)}`),
  };
}

export function uuid(): string {
  if (crypto.randomUUID) return crypto.randomUUID();
  // Browsers leave it out of pages without HTTPS.
  return [...crypto.getRandomValues(new Uint8Array(16))].map((v) => v.toString(16).padStart(2, '0')).join('');
}

/**
 * Keys of requests that must happen once. Trying the same again has the same
 * key, also if the first answer got lost. Something else has another.
 */
export function createKeys(): (request: string) => string {
  const keys = new Map<string, string>();
  return (request) => {
    const key = keys.get(request) ?? uuid();
    keys.set(request, key);
    return key;
  };
}
