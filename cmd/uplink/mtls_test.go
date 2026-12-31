// SPDX-License-Identifier: Apache-2.0

package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Work-Fort/Uplink/internal/config"
)

// authority issues certificates.
type authority struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

func newAuthority(t *testing.T) authority {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must(t, err)
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	must(t, err)
	cert, err := x509.ParseCertificate(der)
	must(t, err)
	return authority{cert, key}
}

// issue writes a certificate and its key to files in dir.
func (a authority) issue(t *testing.T, dir, name string, usage x509.ExtKeyUsage) (certFile, keyFile string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must(t, err)
	der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()),
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), DNSNames: []string{name},
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, ExtKeyUsage: []x509.ExtKeyUsage{usage}}, a.cert, key.Public(), a.key)
	must(t, err)
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	must(t, err)
	certFile, keyFile = filepath.Join(dir, name+".crt"), filepath.Join(dir, name+".key")
	must(t, os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600))
	must(t, os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), 0o600))
	return certFile, keyFile
}

func TestClientCertificates(t *testing.T) {
	each(t, func(d *daemon) {
		mine := d.admin("201", "POST", "/v1/mailboxes", obj{"name": "Mine", "mailbox_class": "MAILBOX_CLASS_AGENT", "assigned_agent_id": "agt_1"})["id"].(string)
		theirs := d.admin("201", "POST", "/v1/mailboxes", obj{"name": "Other", "mailbox_class": "MAILBOX_CLASS_HUMAN"})["id"].(string)
		closed := d.admin("201", "POST", "/v1/mailboxes", obj{"name": "Closed", "mailbox_class": "MAILBOX_CLASS_HUMAN"})["id"].(string)
		// Agents get a person's mailbox only by a rule for that one, and never by a wider one.
		policy := obj{"rules": []obj{
			{"principals": []string{"user:admin"}, "grants": []obj{{"permission": "uplink:policy:admin"}, {"permission": "uplink:policy:read"}, {"permission": "uplink:provider:manage"}}},
			{"principals": []string{"agent:agt_1"}, "grants": []obj{
				{"permission": "uplink:mailbox:read", "scope": obj{"mailbox": mine}}, {"permission": "uplink:mailbox:read", "scope": obj{"mailbox": theirs}},
				{"permission": "uplink:mailbox:read"}, {"permission": "uplink:provider:manage"}}}}}
		d.admin("200", "PUT", "/v1/policy/shared", obj{"draft": obj{"policy": policy}})
		d.stop()

		dir, ca, stranger := d.TempDir(), newAuthority(d.T), newAuthority(d.T)
		caFile := filepath.Join(dir, "ca.crt")
		must(d.T, os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.cert.Raw}), 0o600))
		cert, key := ca.issue(d.T, dir, "uplink.example", x509.ExtKeyUsageServerAuth)
		d.cfg.MTLS = config.MTLS{Addr: freeAddr(d.T), CertFile: cert, KeyFile: key, ClientCAFile: caFile, SANSuffix: "agents.example"}
		d.start()

		get := func(from authority, name, path string) (int, error) {
			certFile, keyFile := from.issue(d.T, d.TempDir(), name, x509.ExtKeyUsageClientAuth)
			pair, err := tls.LoadX509KeyPair(certFile, keyFile)
			must(d.T, err)
			pool := x509.NewCertPool()
			pool.AddCert(ca.cert)
			client := &http.Client{Timeout: 20 * time.Second, Transport: &http.Transport{DisableKeepAlives: true,
				TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{pair}}}}
			res, err := client.Get("https://" + d.cfg.MTLS.Addr + path)
			if err != nil {
				return 0, err
			}
			return res.StatusCode, res.Body.Close()
		}
		if code, err := get(stranger, "agt_1.agents.example", "/v1/mailboxes"); err == nil {
			d.Errorf("a certificate of another authority: %d", code)
		}
		// The directory of Hive arrives in the background.
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			if code, err := get(ca, "agt_1.agents.example", "/v1/mailboxes/"+mine); err == nil && code == 200 {
				break
			} else if time.Now().After(deadline) {
				d.Fatalf("its own mailbox: %d, %v", code, err)
			}
		}
		for name, c := range map[string]struct {
			san, path string
			want      int
		}{
			"a granted one":      {"agt_1.agents.example", "/v1/mailboxes/" + theirs, 200},
			"a person's mailbox": {"agt_1.agents.example", "/v1/mailboxes/" + closed, 404},
			"administration":     {"agt_1.agents.example", "/v1/providers", 403},
			"an unknown agent":   {"agt_2.agents.example", "/v1/mailboxes/" + mine, 404},
			"a deeper name":      {"x.agt_1.agents.example", "/v1/mailboxes/" + mine, 401},
			"another domain":     {"agt_1.example", "/v1/mailboxes/" + mine, 401},
		} {
			if code, err := get(ca, c.san, c.path); err != nil || code != c.want {
				d.Errorf("%s: %d, %v", name, code, err)
			}
		}
	})
}
