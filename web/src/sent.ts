// SPDX-License-Identifier: Apache-2.0
// Sent mail as one list: what this mailbox submitted, each with its copy in Sent once
// a provider has taken it.
import type { Timestamp } from '@bufbuild/protobuf/wkt';
import { timestampMs } from '@bufbuild/protobuf/wkt';
import { DeliveryFolder, type DeliverySummary, type EmailAddress, SubmissionState, type UplinkSubmission as Submission } from '@workfort/proto';
import { APIError, type Client, type Page, type PageRequest } from './client';

type Address = Pick<EmailAddress, 'address' | 'displayName'>;
/** What a row needs of the copy in Sent. */
type Copy = Pick<DeliverySummary, 'id' | 'folder' | 'to' | 'subject' | 'sentAt' | 'receivedAt' | 'isStarred' | 'attachmentCount'>;

export interface Sent {
  /** Undefined only where the service no longer tells. */
  submission?: Submission;
  /** Undefined until a provider has taken it. */
  delivery?: Copy;
  to: readonly Address[];
  subject: string;
  files: number;
  at: Timestamp | undefined;
}

export interface SentFilter {
  q: string;
  state: SubmissionState;
  starred: boolean;
}

/** The most that the service gives at once. */
const FULL = 100;
/** So many pages are read to find what the service can't filter by. */
const DEEP = 5;

/** Undefined for what isn't there, or not for the caller. */
async function maybe<T>(ask: Promise<T>): Promise<T | undefined> {
  try {
    return await ask;
  } catch (err) {
    if (err instanceof APIError && (err.status === 403 || err.status === 404)) return undefined;
    throw err;
  }
}

const some = <T>(of: readonly (T | undefined)[]): T[] => of.filter((x) => x !== undefined);

export async function sentPage(client: Client, mailbox: string, f: SentFilter, page: PageRequest, signal: AbortSignal): Promise<Page<Sent>> {
  const words = f.q.toLowerCase().split(/\s+/).filter(Boolean);
  const copies = (token: string) => client.deliveries(mailbox, { folder: DeliveryFolder.SENT, q: f.q }, { token, size: FULL }, signal);

  const accepted = (delivery: Copy, submission?: Submission): Sent => ({
    submission,
    delivery,
    to: delivery.to.length ? delivery.to : (submission?.recipients ?? []).map((r) => ({ address: r.address, displayName: '' })),
    subject: delivery.subject,
    files: delivery.attachmentCount,
    at: delivery.sentAt ?? delivery.receivedAt,
  });
  /** One that no provider has taken. The service doesn't search or star these. */
  const waiting = async (submission: Submission): Promise<Sent | undefined> => {
    if (f.starred) return undefined;
    const draft = await maybe(client.draft(mailbox, submission.draftId, signal));
    const row: Sent = {
      submission,
      to: draft?.to.length ? draft.to : submission.recipients.map((r) => ({ address: r.address, displayName: '' })),
      subject: draft?.subject ?? '',
      files: draft?.attachments.length ?? 0,
      at: submission.createdAt,
    };
    const text = [row.subject, ...row.to.flatMap((a) => [a.displayName, a.address]), ...submission.recipients.map((r) => r.address)].join('\n').toLowerCase();
    return words.every((w) => text.includes(w)) ? row : undefined;
  };
  const newest = (rows: Sent[], next: string): Page<Sent> => {
    const time = (r: Sent) => (r.at ? timestampMs(r.at) : 0);
    return { items: rows.sort((a, b) => time(b) - time(a)), next };
  };

  const filtered = words.length > 0 || f.starred;
  const rows: Sent[] = [];
  let next = page.token;

  if (filtered && !f.state) {
    // The service searches the copies, so these lead to their submissions.
    const recent = (await client.submissions(mailbox, SubmissionState.UNSPECIFIED, { token: '', size: FULL }, signal)).items;
    const known = new Map(recent.filter((s) => s.deliveryId).map((s) => [s.deliveryId, s]));
    const submissionOf = async (d: Copy) => {
      const found = known.get(d.id);
      if (found) return found;
      const id = (await maybe(client.delivery(mailbox, d.id, signal)))?.submissionId;
      return id ? maybe(client.submission(mailbox, id, signal)) : undefined;
    };
    if (!page.token) rows.push(...some(await Promise.all(recent.filter((s) => !s.deliveryId).map(waiting))));
    for (let n = 0; n < DEEP; n++) {
      const got = await client.deliveries(mailbox, { folder: DeliveryFolder.SENT, q: f.q }, { token: next, size: f.starred ? FULL : page.size }, signal);
      const wanted = got.items.filter((d) => !f.starred || d.isStarred);
      rows.push(...(await Promise.all(wanted.map(async (d) => accepted(d, await submissionOf(d))))));
      next = got.next;
      if (!next || rows.length >= page.size) break;
    }
    return newest(rows, next);
  }

  // The submissions lead. Most of their copies come with one more question, or with a
  // few when only some of them are wanted.
  const known = new Map<string, Copy>();
  for (let n = 0, token = ''; n < (filtered ? DEEP : 1); n++) {
    const got = await copies(token);
    for (const d of got.items) known.set(d.id, d);
    token = got.next;
    if (!token) break;
  }
  const copyOf = async (id: string): Promise<Copy | undefined> => {
    const found = known.get(id);
    if (found || filtered) return found && (!f.starred || found.isStarred) ? found : undefined;
    const d = await maybe(client.delivery(mailbox, id, signal));
    return d && { ...d, attachmentCount: d.attachments.length };
  };
  const row = async (s: Submission): Promise<Sent | undefined> => {
    if (!s.deliveryId) return waiting(s);
    const d = await copyOf(s.deliveryId);
    // It may have been moved out of Sent since.
    return d?.folder === DeliveryFolder.SENT ? accepted(d, s) : undefined;
  };
  for (let n = 0; n < DEEP; n++) {
    const got = await client.submissions(mailbox, f.state, { token: next, size: page.size }, signal);
    rows.push(...some(await Promise.all(got.items.map(row))));
    next = got.next;
    if (!next || rows.length >= (filtered ? page.size : 1)) break;
  }
  return newest(rows, next);
}
