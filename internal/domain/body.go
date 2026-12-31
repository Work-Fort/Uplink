// SPDX-License-Identifier: Apache-2.0

package domain

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
)

// MaxBodyDepth is how many blocks and spans can be inside each other.
const MaxBodyDepth = 8

// BodyBlock is one of a paragraph, a list or a quote. It holds plain text, never
// markup.
type BodyBlock struct {
	Paragraph []BodySpan  `json:"p,omitempty"`
	List      *BodyList   `json:"l,omitempty"`
	Quote     []BodyBlock `json:"q,omitempty"`
}

// BodyList is a list with the blocks of each item.
type BodyList struct {
	Ordered bool          `json:"o,omitempty"`
	Items   [][]BodyBlock `json:"i"`
}

// BodySpan is one of text, emphasis or a link, whose text is Text.
type BodySpan struct {
	Text     string     `json:"t,omitempty"`
	Href     string     `json:"h,omitempty"`
	Strong   bool       `json:"b,omitempty"`
	Emphasis []BodySpan `json:"e,omitempty"`
}

// ValidLink reports whether a message may link to href.
func ValidLink(href string) bool {
	for i := range len(href) {
		if href[i] <= ' ' || href[i] > '~' {
			return false
		}
	}
	scheme, rest, ok := strings.Cut(href, ":")
	switch strings.ToLower(scheme) {
	case "mailto":
		return ok && rest != ""
	case "http", "https":
	default:
		return false
	}
	rest, ok = strings.CutPrefix(rest, "//")
	if end := strings.IndexAny(rest, "/?#"); end >= 0 {
		rest = rest[:end]
	}
	if !ok || strings.ContainsAny(rest, `@\`) || strings.Contains(href, `\`) {
		return false
	}
	u, err := url.Parse(href)
	return err == nil && u.Hostname() != "" && u.User == nil
}

// CheckBlocks makes sure that blocks keep the rules of the contract.
func CheckBlocks(blocks []BodyBlock) error { return checkBlocks(blocks, 1) }

func checkBlocks(blocks []BodyBlock, level int) error {
	if len(blocks) > 0 && level > MaxBodyDepth {
		return fmt.Errorf("%w: a body is nested too deeply", ErrInvalid)
	}
	for _, b := range blocks {
		set := 0
		if b.Paragraph != nil {
			set++
			if err := checkSpans(b.Paragraph, level+1); err != nil {
				return err
			}
		}
		if b.List != nil {
			set++
			for _, item := range b.List.Items {
				if err := checkBlocks(item, level+1); err != nil {
					return err
				}
			}
		}
		if b.Quote != nil {
			set++
			if err := checkBlocks(b.Quote, level+1); err != nil {
				return err
			}
		}
		if set != 1 {
			return fmt.Errorf("%w: a block must be one thing", ErrInvalid)
		}
	}
	return nil
}

func checkSpans(spans []BodySpan, level int) error {
	if len(spans) > 0 && level > MaxBodyDepth {
		return fmt.Errorf("%w: a body is nested too deeply", ErrInvalid)
	}
	for _, s := range spans {
		switch {
		case s.Emphasis != nil:
			if s.Text != "" || s.Href != "" {
				return fmt.Errorf("%w: a span must be one thing", ErrInvalid)
			}
			if err := checkSpans(s.Emphasis, level+1); err != nil {
				return err
			}
		case s.Href != "":
			if !ValidLink(s.Href) {
				return fmt.Errorf("%w: a link in a body", ErrInvalid)
			}
		case s.Text == "":
			return fmt.Errorf("%w: an empty span", ErrInvalid)
		}
	}
	return nil
}

// EncodeBlocks returns the stored form, nil without blocks.
func EncodeBlocks(blocks []BodyBlock) ([]byte, error) {
	if len(blocks) == 0 {
		return nil, nil
	}
	if err := CheckBlocks(blocks); err != nil {
		return nil, err
	}
	return json.Marshal(blocks)
}

// DecodeBlocks reads the stored form. Clients show the text instead of blocks
// that can't be read or break a rule.
func DecodeBlocks(raw []byte) []BodyBlock {
	var blocks []BodyBlock
	if len(raw) == 0 || json.Unmarshal(raw, &blocks) != nil || CheckBlocks(blocks) != nil {
		return nil
	}
	return blocks
}

// HTMLReader makes plain text, and blocks if it can, from the HTML of a message.
// It loads nothing.
type HTMLReader interface {
	ReadHTML(html string) (text string, blocks []BodyBlock)
}

// HTMLSanitizer also makes HTML that is safe to send from what somebody wrote. The
// result is "" when it shows nothing, and stays the same when sanitized again.
type HTMLSanitizer interface {
	HTMLReader
	SanitizeHTML(html string) (string, error)
}
