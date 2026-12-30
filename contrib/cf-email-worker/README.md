# Cloudflare Email Worker for Uplink

Cloudflare Email Routing calls this Worker once for each recipient of a message.
It sends the raw message to Uplink with the envelope (`message.from` and
`message.to`), signed with a shared secret. It keeps nothing.

## Set it up

1. Make a random secret of at least 32 characters. Store it as the secret that the
   connection's `credential_ref` names in Uplink.
2. Create a connection of the kind `CLOUDFLARE_EMAIL_WORKER` in Uplink, and make it
   the inbound connection of the domain.
3. Deploy the Worker, and give it two secrets:
   - `UPLINK_WEBHOOK_URL`: `https://<uplink>/v1/webhooks/inbound/<connection ID>`
   - `UPLINK_WEBHOOK_SECRET`: the secret
4. Turn on Email Routing for the domain, and send its addresses, or everything
   (catch-all), to the Worker.
5. Send a message to an address of the domain. It goes to quarantine, and proves the
   envelope. Then verify the inbound direction of the domain in Uplink. The first
   message can now be reprocessed, and later ones arrive by themselves.

## What it sends

A `POST` with the raw message as its body, and these headers:

| Header | Value |
| --- | --- |
| `X-Uplink-Id` | the SHA-256 of the envelope and the message, so that a repeat is noticed |
| `X-Uplink-Timestamp` | Unix time in seconds; Uplink takes 5 minutes either way |
| `X-Uplink-Mail-From` | `message.from`, percent-encoded |
| `X-Uplink-Rcpt-To` | `message.to`, percent-encoded |
| `X-Uplink-Signature` | `v1=` and the HMAC-SHA256 in hex |

The signature is over these lines, each ending with `\n`, and then the raw body:

```text
uplink-email-v1
<X-Uplink-Timestamp>
<X-Uplink-Id>
<X-Uplink-Mail-From>
<X-Uplink-Rcpt-To>
```

Uplink answers 200 once the message is stored. The Worker refuses the message for
good on 400. After anything else it tries again and then fails, so that Cloudflare
answers with a temporary error and the sender tries again later.
