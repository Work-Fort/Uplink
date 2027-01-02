// SPDX-License-Identifier: Apache-2.0

package bloblink_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Uplink/internal/domain"
	"github.com/Work-Fort/Uplink/internal/infra/bloblink"
)

// broken is a storage that fails.
type broken struct{}

func (broken) Put(context.Context, string, []byte) (string, error) {
	return "", errors.New("private words")
}

func (broken) Read(context.Context, string) (io.ReadSeekCloser, error) {
	return nil, errors.New("private words")
}

func TestRefusedSettings(t *testing.T) {
	key := bytes.Repeat([]byte("k"), 32)
	for _, base := range []string{"", "http://mail.example", "https://", "https://a:b@mail.example", "https://mail.example?a=b", "https://mail.example#a"} {
		if _, err := bloblink.New(base, key, time.Now); err == nil {
			t.Errorf("%q was taken", base)
		}
	}
	if _, err := bloblink.New("https://mail.example", key[1:], time.Now); err == nil {
		t.Error("a short key was taken")
	}
}

func TestHandler(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	links := func(key string) *bloblink.Links {
		l, err := bloblink.New("https://mail.example/v1/files", bytes.Repeat([]byte(key), 32), func() time.Time { return now })
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	l := links("k")
	get := func(method, link string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		l.Handler(broken{}).ServeHTTP(w, httptest.NewRequest(method, link, nil))
		return w
	}
	sign := func(l *bloblink.Links) string {
		link, err := l.SignDownload(t.Context(), domain.StoredObject{ObjectKey: "objects/a", Filename: "a"}, now.Add(time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		return link
	}
	link := sign(l)
	if w := get("GET", link); w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), "private") {
		t.Errorf("a broken storage: %d %s", w.Code, w.Body)
	}
	if w := get("GET", sign(links("x"))); w.Code != http.StatusForbidden {
		t.Errorf("the link of another key: %d", w.Code)
	}
	if w := get("GET", "https://mail.example/v1/files"); w.Code != http.StatusForbidden {
		t.Errorf("no signature: %d", w.Code)
	}
	if w := get("OPTIONS", link); w.Code != http.StatusNoContent || w.Header().Get("Access-Control-Allow-Origin") != "*" ||
		!strings.Contains(w.Header().Get("Access-Control-Allow-Headers"), "x-amz-checksum-sha256") {
		t.Errorf("a preflight: %d %v", w.Code, w.Header())
	}
	now = now.Add(time.Minute)
	if w := get("GET", link); w.Code != http.StatusForbidden {
		t.Errorf("an expired link: %d", w.Code)
	}
}
