# Uplink

WorkFort mail service for people and agents: mailboxes, senders and domains, over
a mail provider that each Fort brings itself.

This version has the service core, the mail API and the web UI: the database,
permissions and administration, deliveries, drafts with their reviews, the outbox,
quarantine, events and storage usage. It sends through [Resend](#resend),
[Amazon SES](#amazon-ses) or [Mailgun](#mailgun), and receives through a
[Cloudflare Email Worker](#cloudflare-email-worker). There is also an adapter for
[your own mail server](#imap-pop3-and-smtp). Mail that comes in through Resend,
Mailgun, IMAP or POP3 stays in quarantine for now.

## Run it

```sh
mise install
mise run build:dev
build/uplink daemon --bootstrap-admin user:<OIDC subject> \
  --oidc-issuer https://id.example.com --oidc-audiences uplink
```

Every flag of `uplink daemon --help` is also an environment variable
(`--oidc-issuer` is `UPLINK_OIDC_ISSUER`) and a key of
`$XDG_CONFIG_HOME/uplink/config.yaml`.

- **Database:** a SQLite file, or PostgreSQL with `--db postgres://...`.
- **Sign-in:** OIDC tokens for people. Agents use client certificates on a
  listener of their own (`--mtls-addr`).
- **Hive** (`--hive-url`): teams, shared bundles, and which agents may act.
  Without it, or when its answers are stale, agents and team grants are refused.
- **Secrets** (`--secrets-dir`): a directory with one file for each secret.
  A `credential_ref` is the name of a file, never the secret itself.
- **Files** (`--storage-backend`): where attachments and quarantined mail are, in a
  bucket, a directory or the database. See [Files](#files). Without it messages have
  no files.

`--bootstrap-admin` gives the first people the right to administer Uplink. It is
read once for each database. Their `uplink:policy:admin` covers every permission,
also ones that later versions add, except those that a rule must name: reading
sensitive mailboxes, sending, approving and authorizing mail, and the quarantine.

### Files

| `--storage-backend` | Files are in | Settings |
| --- | --- | --- |
| `s3` | an S3 or R2 bucket | `--s3-endpoint`, `--s3-region`, `--s3-bucket`, `--s3-access-key-ref`, `--s3-secret-key-ref` (the refs are names of secrets) |
| `fs` | a directory | `--storage-dir`, `--storage-public-url` |
| `db` | the database of Uplink | `--storage-public-url` |

With `--s3-endpoint` the default is `s3`, and Uplink writes no files to its own disk.
Nothing else is ever chosen by itself: settings of two backends together are refused.

With `fs` and `db`, clients upload and download at `/v1/files` of Uplink, with signed
links that expire. `--storage-public-url` is the `https://` URL where they reach Uplink,
for example that of a reverse proxy, which must take bodies of 25 MiB. The key for the
links is in the database.

- Back up the directory of `fs` together with the database.
- `db` needs no other backup, but makes the database as large as all files together.
  It suits a small Fort.
- Changing the backend doesn't move the files that are there. Links to them stop
  working.

### The bucket

With `s3`, clients upload and download files with signed links that go straight to the
bucket, so set it up like this:

- Nothing else uses it, and nothing in it is public.
- CORS allows `PUT` from every origin (`AllowedOrigins: ["*"]`), with the headers
  `content-type` and `x-amz-checksum-sha256`. Desktop and Android apps have local
  origins, and the signature is what protects the bucket.
- Its responses have `X-Content-Type-Options: nosniff`, for example by a rule of
  the CDN in front of it. A signed link can't ask for that header. Links always
  download the file, and never with a type that a browser would run.
- Versioning is off, or a lifecycle rule removes old versions. Otherwise deleted
  files stay.

### Resend

A connection's `credential_ref` names two secrets:

- `<credential_ref>`: an API key with full access. Uplink also reads domains and
  received mail with it.
- `<credential_ref>.webhook`: the signing secret (`whsec_...`) of the webhook. It
  can be several, one on each line, for two endpoints or while one is replaced.

Add one webhook at Resend, to either of these URLs. Both take every event, and
answer 200 once it is stored:

- `https://<uplink>/v1/webhooks/inbound/<connection ID>`
- `https://<uplink>/v1/webhooks/delivery/<connection ID>`

It needs the events `email.received`, `email.delivered`, `email.delivery_delayed`,
`email.bounced` and `email.complained`. Hard bounces and complaints suppress the
address.

Resend doesn't document which of its fields, if any, has the recipients of the SMTP
envelope. So Uplink trusts none of them, and routes no mail from Resend to a mailbox.
Mail that names an address of the connection's domains goes to quarantine. Other
mail can be another Fort's, so it is only logged, without its content, and not listed.

`uplink probe-resend-envelope` tests what Resend shows for Bcc, forwarded and forged
mail. Use a test account and a test domain. Without `--send` it sends nothing:

```sh
uplink probe-resend-envelope --domain mail.example.com --from you@example.org \
  --outsider someone@example.net --smtp-server <host in the MX record>:25 \
  --api-key-file key.txt --send
```

Its result changes nothing by itself: the adapter has to be changed to trust a field.

### Amazon SES

SES is for sending only. The `credential_ref` of a connection names one secret, with
this JSON:

```json
{
  "region": "eu-west-1",
  "access_key_id": "...",
  "secret_access_key": "...",
  "configuration_set": "uplink",
  "sns_topic_arn": "arn:aws:sns:eu-west-1:111122223333:uplink"
}
```

- `role_arn` and `external_id` are optional: a role to take with the keys. Uplink
  never uses keys from its own environment.
- The keys need `ses:SendEmail`, `ses:GetEmailIdentity` and
  `ses:CreateEmailIdentity`. Checking a domain adds it to the account if it isn't
  there, and lists its DNS records.
- `configuration_set` publishes events for Delivery, Bounce, Complaint, Delivery
  delay and Reject to the SNS topic. Without the set and the topic, Uplink doesn't
  learn what became of a message.

Subscribe `https://<uplink>/v1/webhooks/delivery/<connection ID>` to the topic, over
HTTPS and without raw message delivery. Uplink confirms the subscription itself, for
this topic only. Signature version 2 (SHA-256) is better, but version 1, the default
of SNS, works too. Permanent bounces and complaints suppress the address.

SES has no idempotency keys, so Uplink never repeats a call that got no answer. The
events of the message then tell what became of it.

### Mailgun

The `credential_ref` of a connection names one secret, with this JSON:

```json
{
  "api_key": "...",
  "webhook_signing_key": "...",
  "region": "us"
}
```

- `region` is `us` or `eu`. Uplink calls only the API of that region.
- The API key must be able to send, and to read domains, stored messages and logs.
- Checking a domain only reads it (`/v4/domains`), so add it at Mailgun first. Each
  direction needs an active domain, and all DNS records that Mailgun lists for it to
  be valid. For sending that can include the CNAME for tracking.

Add a webhook at Mailgun for delivered messages, permanent and temporary failures, and
spam complaints:

- `https://<uplink>/v1/webhooks/delivery/<connection ID>`

To receive, add a route with
`store(notify="https://<uplink>/v1/webhooks/inbound/<connection ID>")`. Uplink refuses
what `forward()` sends.

Mailgun signs a token with each webhook, but not what the webhook says. So Uplink takes
each token once, for all connections with the same signing key, and believes nothing
else of it:

- What became of a message is read from Mailgun's Logs API, where Uplink looks for it
  for about a day. Without it nothing changes and no address is suppressed. Hard
  bounces and complaints in the logs suppress the address.
- A stored message is fetched from the API, for the domains of the connection only.
  Mailgun shows its `To` header, and not the recipients of the SMTP envelope. So all of
  this mail goes to quarantine.

Mailgun has no idempotency keys, so Uplink never repeats a call that got no answer.

### Cloudflare Email Worker

This is for receiving only, with Cloudflare Email Routing. The Worker is in
[contrib/cf-email-worker](contrib/cf-email-worker/README.md), with how to set it up.
The `credential_ref` names the secret that it shares with Uplink, of at least 32
characters. It can be several, one on each line, while one is replaced.

The Worker signs the real recipient of each message, so mail goes to its mailbox
whatever its headers say. A domain is verified for receiving when its MX records are
Cloudflare's and one signed message for it has arrived. That first message waits in
quarantine and can be reprocessed.

### IMAP, POP3 and SMTP

This is for a mail server of your own, or an account at any other. The
`credential_ref` of a connection (`IMAP_SMTP`) names one secret, with this JSON:

```json
{
  "smtp": {"host": "mail.example.com", "port": 465, "tls_mode": "implicit",
           "username": "team@example.com", "password": "..."},
  "imap": {"host": "mail.example.com", "port": 143, "tls_mode": "starttls",
           "username": "team@example.com", "password": "...", "folder": "INBOX"}
}
```

- `smtp` is for sending. `imap` or `pop3`, but not both, is for receiving. Leave out
  what you don't need. `folder` is optional, and only for `imap`.
- TLS 1.2 or later is required, with a certificate that is valid for `host`. Without
  it Uplink doesn't sign in.
- Servers in a private network need `--allow-private-mail-cidrs`, for example
  `10.1.0.0/16`. Loopback, link-local and cloud metadata addresses are never allowed.

Senders of a domain that sends through such a connection can be used at once, while the
connection is enabled: the mail server decides itself what the account may send, so no
domain has to be verified. Checking the domain for sending signs in to the SMTP server,
and says `VERIFIED` or `FAILED`.

Signing in doesn't prove that mail for a domain comes to the account. So for receiving,
such domains are `UNSUPPORTED`, and **all mail from it goes to quarantine, unless a
person has the whole inbox imported.**

Uplink reads an account about once a minute, while a domain receives through its
connection. It starts with the mail that arrives after that, and never brings in older
mail. It starts over in the same way when the account, the folder, its UIDVALIDITY or
the domains of the connection change. Nothing in the account is changed: mail isn't
deleted, nor marked as read. A POP3 server must have `UIDL`.

SMTP has no idempotency keys, so Uplink never repeats a message that the server may
have taken.

#### Importing a whole inbox

A person can decide that everything in the inbox of a connection goes to one mailbox,
at `/v1/providers/{connection_id}/inbox-import`. That includes forwards, aliases and Bcc
mail: no header chooses another mailbox. It needs `uplink:provider:manage`, and
`uplink:mailbox:manage` for the mailbox. Agents can't do it.

- `PUT` with a `mailbox_id` and an `import_mode` starts the import, or replaces the one
  that is there. It needs a complete and fresh directory from Hive, if one is set.
- `POST .../revoke` ends the import. What was imported stays in the mailbox.
- `POST .../preview` is optional. It shows the account, everybody who can read the mailbox
  now, and a `consent_digest`. A `PUT` that sends the digest or the revisions back is
  refused when they have changed.

In the web UI that is Settings, Providers, Inbox import.

- `NEW_ONLY` takes the mail that arrives after the `PUT`. Uplink reads where the inbox
  ends during the call, so the server must answer then. `INCLUDE_EXISTING` also takes
  all that is there.
- The import is for one folder of one account. When the secret leads to another one, the
  import ends, and has to be started again. A new password changes nothing.
- When the UIDVALIDITY of the folder changes, it goes on with the mail that arrives
  after that.
- It proves nothing about a domain, lets nobody send, and releases nothing from
  quarantine. Messages over a limit still go there.
- Whoever gets the right to read the mailbox later can read what was imported.

## Quarantine

People with `uplink:quarantine:manage` see who quarantined mail claims to be from and
for, its subject, its text and the names of its files. All of that is unproven.
`reprocess` routes a message again. With `--mailbox`, or `target_mailbox_id` in the
API, it releases the message into a mailbox that the caller can read, for a sensitive
one with `uplink:mailbox:read_sensitive`. A message over a limit can't be released.

## API

The contract is `workfort.uplink.v1` in
[Work-Fort/Proto](https://github.com/Work-Fort/Proto): connections, domains,
sender identities, suppressions, mailboxes, deliveries, drafts, submissions,
send authorizations, quarantine, each person's own preferences, events (also as a
WebSocket at `/v1/events/stream`) and the webhooks of providers under `/v1/`.
`GET /v1/storage/usage` is `workfort.common.v1`. Permissions are
`workfort.policy.v1` at `/v1/policy/shared`, and `GET /ui/health` is the
service's manifest.

A person's mailbox is closed to agents, unless a rule of the policy names the agent
(`agent:<id>`) and exactly that mailbox. Teams, groups, bundles and wildcards never
open it. A sensitive one needs `uplink:mailbox:read_sensitive` in that rule.

An agent only drafts, and a person sends what it wrote, unless somebody with
`uplink:mailbox:authorize_send` authorizes it at
`/v1/mailboxes/{mailbox_id}/send-authorizations`. That is for one agent, one
mailbox and one sender, to any recipient or to a list of exact addresses, with
limits or without. The agent then submits with `submit-authorized`. Revoking or
changing the authorization stops what no provider was asked to send yet. In the web
UI that is Settings, Agent sending.

## Command line

The same binary is a client of a running Uplink:

```sh
export UPLINK_URL=https://uplink.example.com UPLINK_TOKEN_FILE=~/.config/uplink/token
uplink mailboxes list
uplink mail list <mailbox-id> --folder inbox --query invoice
uplink mail list <mailbox-id> --important
uplink mail list <mailbox-id> --starred
uplink mail update <mailbox-id> <delivery-id> --not-important
uplink drafts create <mailbox-id> --from <sender-identity-id> --to kim@example.org \
  --subject Plans --body-file plans.txt
uplink drafts update <mailbox-id> <draft-id> --html-file plans.html
uplink drafts attach <mailbox-id> <draft-id> plans.pdf
uplink drafts submit <mailbox-id> <draft-id>
uplink events watch --mailbox <mailbox-id>
```

There are also `health`, `submissions` and `storage usage`. These manage Uplink:

```sh
uplink providers create --name Main --kind resend --credential-ref <name of a secret>
uplink domains create --domain mail.example.com --outbound <provider-id>
uplink domains verify <domain-id> --direction outbound
uplink senders create --domain <domain-id> --mailbox <mailbox-id> --address team@mail.example.com
uplink suppressions list
uplink quarantine list
uplink quarantine get <item-id>
uplink quarantine reprocess <item-id> --mailbox <mailbox-id>
uplink inbox-import set <provider-id> --mailbox <mailbox-id> --mode new_only
uplink sending create <mailbox-id> --sender <sender-id> --agent <agent-id> \
  --recipient-mode allowlist --recipient kim@example.org --limit-mode limited --daily-limit 20
uplink policy get --hujson > policy.hujson
uplink policy set --file policy.hujson
```

`--help` has the rest.
`--json` prints ProtoJSON of the contract instead of tables.

- **Sign-in:** a file with a token (`--token-file`, or `--credentials-file`, which
  can also be JSON with a `token`), or a client certificate (`--client-cert`,
  `--client-key`). Each connection flag is also an environment variable, which
  `--help` names.
- **Revisions:** changes apply to the current revision, unless `--revision` names
  the one that you looked at. Then a newer one is a conflict.
- **Attachments** go directly to and from the file storage, without your sign-in. If its
  certificate is from an authority of your own, name that with `--storage-ca-cert`.
- **Formatted mail:** `--html` or `--html-file` gives a draft an HTML body. Uplink keeps
  only simple formatting and links (`http`, `https`, `mailto`), and sends it with a
  plain text part: the one of `--body`, or else one that it makes from the HTML. A new
  `--body` alone makes the draft plain text again.
- **Secrets** never go on the command line. `--credential-ref` is the name of one,
  which also has the servers, regions and other settings of the provider.
- **An inbox import** starts with `inbox-import set`. With the `--preview-token` of
  `inbox-import preview` it only starts if nothing has changed since.
- **Agents** send their own drafts with `drafts submit --authorization`, under a rule
  of `uplink sending`. A rule applies until it is revoked. Without any limits it has
  `--recipient-mode any --limit-mode unlimited`.
- **Sending** happens at once with `drafts submit`. If the answer gets lost, the command
  says how to try again without sending twice.

## Develop

```sh
mise run ci
```

The web UI in `web/` is a Module Federation remote that Scope loads from `/ui/`.
Releases have it inside the binary: `mise run web:build` builds it and the Go tag
`ui` embeds it. A build without the tag serves a placeholder instead.
`mise run web:test` checks and tests the UI alone. `web/public/mfe-verify.json`
has the journeys for Scope's `mfe-verify`.

The tests of the database also run on PostgreSQL when
`UPLINK_TEST_POSTGRES_DSN` names a server where they may create databases.

`internal/domain` has the types, rules and ports, and uses the standard library
only. `internal/app` has the use cases, `internal/infra` the adapters, and
`cmd/uplink` wires them. `internal/cli` has the client commands and
`internal/client` calls the API for them; both know only the contract.
`internal/architecture_test.go` checks this.

Apache-2.0
