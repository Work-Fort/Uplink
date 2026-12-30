// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strconv"
	"testing"

	"github.com/Work-Fort/Uplink/internal/config"
	"github.com/Work-Fort/Uplink/internal/domain"
	"github.com/Work-Fort/Uplink/internal/infra/mailservertest"
)

// The daemon's own adapter never connects to this machine, whatever is allowed.
func TestTheDaemonRefusesLoopback(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	reached := make(chan struct{})
	go func() {
		if c, err := l.Accept(); err == nil {
			_ = c.Close()
			close(reached)
		}
	}()
	defer l.Close() //nolint:errcheck // a test listener
	_, port, err := net.SplitHostPort(l.Addr().String())
	must(t, err)
	n, err := strconv.Atoi(port)
	must(t, err)
	section := mailservertest.Section(n, "implicit")
	section["host"] = "127.0.0.1"

	all := providers(&config.Config{PrivateMail: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}})
	if len(all) != len(adapters)+1 {
		t.Errorf("%d adapters", len(all))
	}
	puller := all[domain.AdapterIMAPSMTP].(domain.CheckpointPuller)
	_, err = puller.Pull(context.Background(), domain.Account{Credential: domain.NewSecret(mailservertest.Secret(obj{"imap": section}))},
		func(domain.PullScope) (string, bool, error) { return "", false, errors.New("signed in") })
	select {
	case <-reached:
		t.Error("connected to loopback")
	default:
	}
	if err == nil {
		t.Error("no error")
	}
}
