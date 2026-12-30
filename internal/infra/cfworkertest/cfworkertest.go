// SPDX-License-Identifier: Apache-2.0

// Package cfworkertest signs mail as the Email Worker does. Only tests import it.
package cfworkertest

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// Secret makes a synthetic secret.
func Secret(name string) string {
	sum := sha256.Sum256([]byte("synthetic " + name))
	return hex.EncodeToString(sum[:])
}

// Sign returns the headers of a call with a raw message.
func Sign(secret, id string, at time.Time, from, to string, raw []byte) http.Header {
	stamp, from, to := strconv.FormatInt(at.Unix(), 10), url.PathEscape(from), url.PathEscape(to)
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte("uplink-email-v1\n" + stamp + "\n" + id + "\n" + from + "\n" + to + "\n")) // never fails
	_, _ = mac.Write(raw)
	h := http.Header{}
	for k, v := range map[string]string{"Id": id, "Timestamp": stamp, "Mail-From": from, "Rcpt-To": to, "Signature": "v1=" + hex.EncodeToString(mac.Sum(nil))} {
		h.Set("X-Uplink-"+k, v)
	}
	return h
}
