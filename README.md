# Uplink

WorkFort mail service for people and agents: mailboxes, senders and domains, over
a mail provider that each Fort brings itself.

This version has the service core and the mail API: the database, permissions and
administration, deliveries, drafts with their reviews, the outbox, quarantine,
events and storage usage. Provider adapters and the web UI come later, so no mail
comes in or goes out yet.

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
- **Files** (`--s3-endpoint`, `--s3-region`, `--s3-bucket`, `--s3-access-key-ref`,
  `--s3-secret-key-ref`): the S3 or R2 bucket for attachments and quarantined
  mail. The two refs are names of secrets. Without them messages have no files.

`--bootstrap-admin` gives the first people the right to administer Uplink. It is
read once for each database, and doesn't let them read mail.

### The bucket

Clients upload and download files with signed links that go straight to the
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

## API

The contract is `workfort.uplink.v1` in
[Work-Fort/Proto](https://github.com/Work-Fort/Proto): connections, domains,
sender identities, suppressions, mailboxes, deliveries, drafts, submissions,
quarantine and events (also as a WebSocket at `/v1/events/stream`) under `/v1/`.
`GET /v1/storage/usage` is `workfort.common.v1`. Permissions are
`workfort.policy.v1` at `/v1/policy/shared`, and `GET /ui/health` is the
service's manifest.

## Develop

```sh
mise run ci
```

The tests of the database also run on PostgreSQL when
`UPLINK_TEST_POSTGRES_DSN` names a server where they may create databases.

`internal/domain` has the types, rules and ports, and uses the standard library
only. `internal/app` has the use cases, `internal/infra` the adapters, and
`cmd/uplink` wires them. `internal/architecture_test.go` checks this.

Apache-2.0
