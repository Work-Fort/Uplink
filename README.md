# Uplink

WorkFort mail service for people and agents: mailboxes, senders and domains, over
a mail provider that each Fort brings itself.

This version has the service core: the database, the permissions and the
administration API. Provider adapters, reading and sending mail, and the web UI
come later.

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

`--bootstrap-admin` gives the first people the right to administer Uplink. It is
read once for each database, and doesn't let them read mail.

## API

The contract is `workfort.uplink.v1` in
[Work-Fort/Proto](https://github.com/Work-Fort/Proto): connections, domains,
sender identities, suppressions and mailboxes under `/v1/`. Permissions are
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
