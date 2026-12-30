// SPDX-License-Identifier: Apache-2.0

// A Cloudflare Email Worker that passes each message on to Uplink, with the
// envelope that Cloudflare received it with. It keeps nothing.
//
// Settings (see README.md):
//   UPLINK_WEBHOOK_URL     https://<uplink>/v1/webhooks/inbound/<connection ID>
//   UPLINK_WEBHOOK_SECRET  the secret that the connection's credential_ref names

const VERSION = "uplink-email-v1";
const TRIES = 3;
const TIMEOUT_MS = 30_000;

const encoder = new TextEncoder();
const hex = (buffer) => [...new Uint8Array(buffer)].map((b) => b.toString(16).padStart(2, "0")).join("");

function concat(text, bytes) {
  const head = encoder.encode(text);
  const out = new Uint8Array(head.length + bytes.length);
  out.set(head);
  out.set(bytes, head.length);
  return out;
}

export default {
  async email(message, env) {
    const url = new URL(env.UPLINK_WEBHOOK_URL);
    if (url.protocol !== "https:") throw new Error("UPLINK_WEBHOOK_URL must be https");
    // A trailing line break is easy to paste along, and Uplink ignores it too.
    const secret = (env.UPLINK_WEBHOOK_SECRET ?? "").trim();
    if (secret.length < 32) throw new Error("UPLINK_WEBHOOK_SECRET must have at least 32 characters");
    const key = await crypto.subtle.importKey("raw", encoder.encode(secret), { name: "HMAC", hash: "SHA-256" }, false, ["sign"]);

    const raw = new Uint8Array(await new Response(message.raw).arrayBuffer());
    // Headers have only ASCII. An address can have more.
    const from = encodeURIComponent(message.from ?? "");
    const to = encodeURIComponent(message.to);
    // The same message for the same recipient has the same ID, so that Uplink
    // notices when it comes again.
    const id = hex(await crypto.subtle.digest("SHA-256", concat(`${from}\n${to}\n`, raw)));

    let status = 0;
    for (let attempt = 1; attempt <= TRIES; attempt++) {
      if (attempt > 1) await new Promise((resolve) => setTimeout(resolve, 1000 * (attempt - 1)));
      const timestamp = String(Math.floor(Date.now() / 1000));
      const signature = await crypto.subtle.sign("HMAC", key, concat(`${VERSION}\n${timestamp}\n${id}\n${from}\n${to}\n`, raw));
      try {
        const response = await fetch(url, {
          method: "POST",
          redirect: "manual",
          signal: AbortSignal.timeout(TIMEOUT_MS),
          headers: {
            "Content-Type": "message/rfc822",
            "X-Uplink-Id": id,
            "X-Uplink-Timestamp": timestamp,
            "X-Uplink-Mail-From": from,
            "X-Uplink-Rcpt-To": to,
            "X-Uplink-Signature": `v1=${hex(signature)}`,
          },
          body: raw,
        });
        await response.body?.cancel();
        status = response.status;
      } catch {
        status = 0; // no answer
      }
      if (status === 200) return; // Uplink has stored it
      if (status === 400) {
        message.setReject("Message refused"); // it never will
        return;
      }
      if (status >= 300 && status < 500 && status !== 429) break; // the settings are wrong
    }
    // An error makes Cloudflare answer with a temporary failure, and the sender
    // tries again later. Nothing of the message is in the log.
    throw new Error(`Uplink did not take the message (${status})`);
  },
};
