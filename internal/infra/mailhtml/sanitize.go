// SPDX-License-Identifier: Apache-2.0

package mailhtml

import (
	"slices"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"

	"github.com/Work-Fort/Uplink/internal/domain"
)

var _ domain.HTMLSanitizer = Reader{}

var (
	// kept are the elements that formatting needs. None has an attribute but the href
	// of a link.
	kept = []atom.Atom{atom.P, atom.Div, atom.Br, atom.Strong, atom.B, atom.Em, atom.I, atom.U, atom.Ul, atom.Ol, atom.Li, atom.Blockquote, atom.Code, atom.Pre,
		atom.H1, atom.H2, atom.H3}
	// around are where the text between two elements is only the layout of the source.
	around = []atom.Atom{atom.Ul, atom.Ol}
)

// SanitizeHTML implements domain.HTMLSanitizer. It writes new markup from what it
// knows, so nothing of the source gets through as it was.
func (Reader) SanitizeHTML(source string) (string, error) {
	// Elements that may not be in each other are moved when they are read again. Few
	// rounds end that, so that sanitizing the result changes nothing.
	const rounds = 4
	for range rounds {
		doc, err := html.Parse(strings.NewReader(source))
		if err != nil {
			return "", domain.Invalid("body_html", "it is nested too deeply")
		}
		root := &html.Node{Type: html.DocumentNode}
		keep(root, doc)
		if !visible(root) {
			return "", nil
		}
		var out strings.Builder
		if err := html.Render(&out, root); err != nil {
			return "", domain.Invalid("body_html", "it can't be read")
		}
		if out.String() == source {
			break
		}
		source = out.String()
	}
	return source, nil
}

func visible(n *html.Node) bool {
	if n.Type == html.TextNode && strings.TrimSpace(n.Data) != "" {
		return true
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if visible(c) {
			return true
		}
	}
	return false
}

// keep adds the children of from to to, without what isn't allowed.
func keep(to, from *html.Node) {
	for c := from.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.TextNode {
			if text := clean(c.Data); text != "" && (!slices.Contains(around, to.DataAtom) || strings.TrimSpace(text) != "") {
				to.AppendChild(&html.Node{Type: html.TextNode, Data: text})
			}
			continue
		}
		if c.Type != html.ElementNode {
			continue
		}
		a := c.DataAtom
		if c.Namespace != "" || a != atom.Head && slices.Contains(skipped, a) || hidden(c) {
			continue
		}
		var attrs []html.Attribute
		switch {
		case slices.Contains(kept, a):
		case a == atom.A:
			href := strings.TrimSpace(attr(c, "href"))
			if !domain.ValidLink(href) {
				keep(to, c)
				continue
			}
			attrs = []html.Attribute{{Key: "href", Val: href}}
		case slices.Contains(block, a):
			a = atom.Div // its text stays on lines of its own
		default:
			keep(to, c)
			if a == atom.Td || a == atom.Th {
				to.AppendChild(&html.Node{Type: html.TextNode, Data: " "})
			}
			continue
		}
		n := &html.Node{Type: html.ElementNode, DataAtom: a, Data: a.String(), Attr: attrs}
		to.AppendChild(n)
		keep(n, c)
	}
}
