// SPDX-License-Identifier: Apache-2.0

package client

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	uplinkv1 "github.com/Work-Fort/Proto/gen/go/workfort/uplink/v1"
)

// storageURL refuses links that aren't https, whatever else an answer says.
func storageURL(link string) error {
	u, err := url.Parse(link)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return errors.New("the link is not one of storage: it must be https:// without a user")
	}
	return nil
}

func (c *Client) link(ctx context.Context, segments ...string) (*uplinkv1.AttachmentDownloadLink, error) {
	l, err := ask[uplinkv1.AttachmentDownloadLink](ctx, c, "POST", nil, nil, segments...)
	if err != nil {
		return nil, err
	}
	return l, storageURL(l.Url)
}

// transfer calls storage directly. The signature in the link is all that it needs,
// so it gets nothing that signs in to Uplink.
func (c *Client) transfer(req *http.Request, what string) (*http.Response, error) {
	res, err := c.storage.Do(req)
	if err != nil {
		return nil, fmt.Errorf("the %s failed: %w", what, bare(err))
	}
	if res.StatusCode != http.StatusOK && (res.StatusCode < 200 || res.StatusCode > 299 || req.Method == http.MethodGet) {
		_ = res.Body.Close()
		return nil, fmt.Errorf("the %s failed: storage answered HTTP %d", what, res.StatusCode)
	}
	return res, nil
}

// Download writes the file of a link to w, and fails when it isn't the one that
// the link promised. By then w has got some of it.
func (c *Client) Download(ctx context.Context, l *uplinkv1.AttachmentDownloadLink, w io.Writer) error {
	if err := storageURL(l.Url); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, l.Url, nil)
	if err != nil {
		return bare(err)
	}
	res, err := c.transfer(req, "download")
	if err != nil {
		return err
	}
	defer res.Body.Close() //nolint:errcheck // only read
	sum := sha256.New()
	n, err := io.Copy(io.MultiWriter(w, sum), io.LimitReader(res.Body, l.SizeBytes+1))
	if err != nil {
		return fmt.Errorf("the download failed: %w", bare(err))
	}
	if n != l.SizeBytes || l.Sha256 != "" && !strings.EqualFold(l.Sha256, hex.EncodeToString(sum.Sum(nil))) {
		return errors.New("the download failed: the file is not the one that Uplink knows")
	}
	return nil
}

// Attach adds a file to a draft of this revision. The bytes go straight to storage.
func (c *Client) Attach(ctx context.Context, mailbox, draft string, revision int64, filename, mediaType string, file io.ReadSeeker) (*uplinkv1.Draft, error) {
	sum := sha256.New()
	size, err := io.Copy(sum, file)
	if err != nil {
		return nil, fmt.Errorf("read the file: %w", err)
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return nil, fmt.Errorf("read the file: %w", err)
	}
	intent, err := ask[uplinkv1.DraftAttachmentUploadIntent](ctx, c, "POST", nil, &uplinkv1.CreateDraftAttachmentUploadIntentRequest{
		ExpectedRevision: revision, Filename: filename, MediaType: mediaType, SizeBytes: size, Sha256: hex.EncodeToString(sum.Sum(nil)),
	}, "mailboxes", mailbox, "drafts", draft, "attachments", "upload-intent")
	if err != nil {
		return nil, err
	}
	if err := storageURL(intent.UploadUrl); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, intent.UploadUrl, io.LimitReader(file, size))
	if err != nil {
		return nil, bare(err)
	}
	req.ContentLength = size
	for name, value := range intent.RequiredHeaders {
		req.Header.Set(name, value)
	}
	res, err := c.transfer(req, "upload")
	if err != nil {
		return nil, err
	}
	_ = res.Body.Close()
	return ask[uplinkv1.Draft](ctx, c, "POST", nil, &uplinkv1.FinalizeDraftAttachmentRequest{ExpectedRevision: revision},
		"mailboxes", mailbox, "drafts", draft, "attachments", intent.AttachmentId, "finalize")
}
