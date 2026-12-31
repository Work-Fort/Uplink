// SPDX-License-Identifier: Apache-2.0

package app_test

import (
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/mail"
	"net/textproto"
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Uplink/internal/app"
	"github.com/Work-Fort/Uplink/internal/domain"
	"github.com/Work-Fort/Uplink/internal/infra/mailhtml"
	"github.com/Work-Fort/Uplink/internal/infra/resend"
	"github.com/Work-Fort/Uplink/internal/infra/resendtest"
)

const (
	unsafeHTML = `<p onclick="x()">Hello <b style="color:red">Kim</b>, <a href="https://example.org/plans" target="_blank">the plans</a><script>secret()</script></p>` +
		`<iframe src="https://evil.example"></iframe><ul><li>Übersicht</li><li><a href="javascript:x()">two</a></li></ul>`
	safeHTML = `<p>Hello <b>Kim</b>, <a href="https://example.org/plans">the plans</a></p><ul><li>Übersicht</li><li>two</li></ul>`
	safeText = "Hello Kim, the plans (https://example.org/plans)\n\n- Übersicht\n- two"
)

// parts are the types of a message, each in those around it, and the bodies of its texts.
func parts(t *testing.T, raw string) (shape string, bodies map[string]string) {
	t.Helper()
	m, err := mail.ReadMessage(strings.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	bodies = map[string]string{}
	var walk func(h textproto.MIMEHeader, body io.Reader) string
	walk = func(h textproto.MIMEHeader, body io.Reader) string {
		kind, params, err := mime.ParseMediaType(h.Get("Content-Type"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(kind, "multipart/") {
			data, err := io.ReadAll(body)
			if err != nil {
				t.Fatal(err)
			}
			bodies[kind+h.Get("Content-Disposition")] = strings.ReplaceAll(string(data), "\r\n", "\n")
			return strings.TrimPrefix(kind, "text/")
		}
		var inside []string
		for r := multipart.NewReader(body, params["boundary"]); ; {
			p, err := r.NextPart() // it decodes quoted-printable
			if err == io.EOF {
				return strings.TrimPrefix(kind, "multipart/") + "(" + strings.Join(inside, " ") + ")"
			}
			if err != nil {
				t.Fatal(err)
			}
			inside = append(inside, walk(p.Header, p))
		}
	}
	return walk(textproto.MIMEHeader(m.Header), m.Body), bodies
}

// rich sends a formatted message without and with a file, and then a plain one. raw
// returns the messages that the provider got.
func rich(f *fort, raw func() []string) {
	f.Helper()
	ctx := f.Context()
	content := domain.DraftContent{SenderIdentityID: f.sender.ID, Subject: "Plans", BodyHTML: unsafeHTML, To: []domain.EmailAddress{{Address: "kim@example.org"}}}
	made, err := f.mail.CreateDraft(ctx, ann, f.box.ID, content)
	f.ok(err)
	for i, file := range []bool{false, true} {
		d := made
		if file {
			d, err = f.mail.CreateDraft(ctx, ann, f.box.ID, content)
			f.ok(err)
			d = f.attached(ann, d, "a.txt", "the file")
		}
		s, err := f.submit(d, fmt.Sprint("rich-", file))
		f.ok(err)
		f.ok(f.send.Once(ctx))
		if s = f.submission(s.ID); s.State != domain.SubmissionAccepted || len(raw()) != i+1 {
			f.Fatalf("%s after %d messages", s.State, len(raw()))
		}
		shape, bodies := parts(f.T, raw()[i])
		want := "alternative(plain html)"
		if file {
			want = "mixed(alternative(plain html) plain)"
		}
		if shape != want || bodies["text/plain"] != safeText || bodies["text/html"] != safeHTML {
			f.Errorf("%s, not %s:\n%q", shape, want, bodies)
		}
		// The copy is shown as text and blocks, as mail that came in is.
		_, c, err := f.mail.Delivery(ctx, ann, f.box.ID, s.DeliveryID)
		f.ok(err)
		if blocks := domain.DecodeBlocks(c.Blocks); c.BodyHTML != safeHTML || c.BodyText != safeText || !c.HasHTML || len(blocks) != 2 || blocks[1].List == nil {
			f.Errorf("the copy is %+v", c)
		}
	}
	s, err := f.submit(f.draft(ann, "kim@example.org"), "plain")
	f.ok(err)
	f.ok(f.send.Once(ctx))
	if s = f.submission(s.ID); s.State != domain.SubmissionAccepted || len(raw()) != 3 {
		f.Fatalf("%s after %d messages", s.State, len(raw()))
	}
	if shape, bodies := parts(f.T, raw()[2]); shape != "plain" || strings.TrimSuffix(bodies["text/plain"], "\n") != "Hello" { // SMTP ends the last line
		f.Errorf("a plain message is %s: %q", shape, bodies)
	}
}

func TestRichHTMLDraftSanitizeAndMultipartSend(t *testing.T) {
	t.Run("draft", func(t *testing.T) {
		each(t, func(f *fort) {
			ctx := f.Context()
			c := domain.DraftContent{SenderIdentityID: f.sender.ID, Subject: "Plans", BodyHTML: unsafeHTML, To: []domain.EmailAddress{{Address: "kim@example.org"}}}
			d, err := f.mail.CreateDraft(ctx, ann, f.box.ID, c)
			f.ok(err)
			if d.BodyHTML != safeHTML || d.BodyText != safeText {
				f.Errorf("%q\n%q", d.BodyHTML, d.BodyText)
			}
			if got, err := f.mail.Draft(ctx, ann, f.box.ID, d.ID); err != nil || got.BodyHTML != safeHTML || got.SnapshotHash() != d.SnapshotHash() {
				f.Errorf("%+v, %v", got, err)
			}
			// The same text with another form is another snapshot, and one that was seen before
			// can't be sent any more.
			update := func(html, text string) domain.Draft {
				f.Helper()
				now, err := f.mail.Draft(ctx, ann, f.box.ID, d.ID)
				f.ok(err)
				c.BodyHTML, c.BodyText = html, text
				now, err = f.mail.UpdateDraft(ctx, ann, f.box.ID, d.ID, now.Revision, c)
				f.ok(err)
				return now
			}
			changed := update(`<p>Hello <i>Kim</i><img src=x onerror=x()></p>`, safeText)
			if changed.BodyHTML != "<p>Hello <i>Kim</i></p>" || changed.BodyText != safeText || changed.Revision != 2 || changed.SnapshotHash() == d.SnapshotHash() {
				f.Errorf("%+v", changed)
			}
			_, err = f.mail.Submit(ctx, ann, f.box.ID, d.ID, app.SubmitDraft{ExpectedRevision: 2, SnapshotHash: d.SnapshotHash(), IdempotencyKey: "old"})
			f.fails(err, domain.ErrSnapshotConflict)
			if same := update(`<p>Hello <i>Kim</i></p>`, safeText); same.Revision != 2 {
				f.Errorf("nothing changed, but the revision is %d", same.Revision)
			}
			for _, html := range []string{"", "<p><br></p><script>x()</script>"} {
				if plain := update(html, "Hello"); plain.BodyHTML != "" || plain.BodyText != "Hello" || plain.SnapshotHash() == changed.SnapshotHash() {
					f.Errorf("%q: %+v", html, plain)
				}
			}
			c.BodyHTML = strings.Repeat("<div>", 5000) + "a"
			_, err = f.mail.CreateDraft(ctx, ann, f.box.ID, c)
			f.fails(err, domain.ErrInvalid)
		})
	})
	t.Run("resend", func(t *testing.T) {
		each(t, func(f *fort) {
			api := resendtest.For(f.T)
			f.send = app.NewDispatcher(f.Store, f.auth, domain.ProviderRegistry{domain.AdapterResend: resend.New(resend.Config{BaseURL: api.URL, Transport: api.Client().Transport, Now: f.now})},
				secrets{}, f.objects, mailhtml.Reader{}, f.now)
			ctx := f.Context()
			html, err := f.mail.CreateDraft(ctx, ann, f.box.ID, domain.DraftContent{SenderIdentityID: f.sender.ID, Subject: "Plans", BodyHTML: unsafeHTML, To: []domain.EmailAddress{{Address: "kim@example.org"}}})
			f.ok(err)
			for i, d := range []domain.Draft{html, f.attached(ann, f.draft(ann, "kim@example.org"), "a.txt", "the file")} {
				s, err := f.submit(d, fmt.Sprint("key-", i))
				f.ok(err)
				f.ok(f.send.Once(ctx))
				if s = f.submission(s.ID); s.State != domain.SubmissionAccepted {
					f.Fatal(s.State)
				}
			}
			sent := api.Sent()
			if len(sent) != 2 || sent[0].Body["text"] != safeText || sent[0].Body["html"] != safeHTML {
				f.Fatalf("%v", sent)
			}
			if _, there := sent[1].Body["html"]; there || sent[1].Body["text"] != "Hello" {
				f.Errorf("%v", sent[1].Body)
			}
		})
	})
	t.Run("ses", func(t *testing.T) {
		eachSplit(t, func(f *split) {
			rich(f.fort, func() (out []string) {
				for _, m := range f.aws.Sent() {
					out = append(out, string(m.Raw))
				}
				return out
			})
		})
	})
	t.Run("smtp", func(t *testing.T) {
		eachOwn(t, func(f *own) {
			f.verify()
			rich(f.fort, func() (out []string) {
				for _, m := range f.smtp.Taken() {
					out = append(out, m.Data)
				}
				return out
			})
		})
	})
	t.Run("mailgun", func(t *testing.T) {
		eachGunned(t, func(f *gunned) {
			rich(f.fort, func() (out []string) {
				for _, m := range f.api.Sent() {
					if slices.Contains(m.Fields, "html") {
						f.Error("the HTML is there twice")
					}
					out = append(out, string(m.Raw))
				}
				return out
			})
		})
	})
}
