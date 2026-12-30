// SPDX-License-Identifier: Apache-2.0

// Package mailhtml reads the HTML of messages. It gives plain text and typed
// blocks, never markup, and loads nothing that the HTML refers to.
package mailhtml

import (
	"fmt"
	"slices"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"

	"github.com/Work-Fort/Uplink/internal/domain"
)

// maxNodes bounds the blocks and spans of one message. One with more has only
// its text.
const maxNodes = 20000

// Reader implements domain.HTMLReader.
type Reader struct{}

var _ domain.HTMLReader = Reader{}

// ReadHTML implements domain.HTMLReader.
func (Reader) ReadHTML(source string) (string, []domain.BodyBlock) {
	doc, err := html.Parse(strings.NewReader(source))
	if err != nil { // it is nested too deeply
		return flat(source), nil
	}
	w := &writer{}
	w.children(doc, style{})
	blocks := w.finish()
	text := strings.TrimSpace(blockText(blocks))
	if w.nodes > maxNodes || domain.CheckBlocks(blocks) != nil {
		blocks = nil
	}
	return text, blocks
}

// flat is the text without any structure.
func flat(source string) string {
	var out strings.Builder
	t, hidden := html.NewTokenizer(strings.NewReader(source)), atom.Atom(0)
	for {
		switch t.Next() {
		case html.ErrorToken: // the end
			return strings.Join(strings.Fields(out.String()), " ")
		case html.TextToken:
			if hidden == 0 {
				out.Write(t.Text())
			}
		case html.StartTagToken:
			name, _ := t.TagName()
			if a := atom.Lookup(name); hidden == 0 && a != atom.Head && slices.Contains(skipped, a) {
				hidden = a
			}
			out.WriteByte(' ')
		case html.EndTagToken:
			name, _ := t.TagName()
			if hidden != 0 && atom.Lookup(name) == hidden {
				hidden = 0
			}
			out.WriteByte(' ')
		}
	}
}

// style is what holds for the text inside of an element.
type style struct {
	strong, em, pre bool
	href            string
}

// writer collects the blocks of one level.
type writer struct {
	level  int // of its blocks, from 0
	blocks []domain.BodyBlock
	line   []domain.BodySpan
	nodes  int
}

var (
	skipped = []atom.Atom{atom.Script, atom.Style, atom.Head, atom.Title, atom.Template, atom.Iframe, atom.Object, atom.Embed, atom.Svg, atom.Math, atom.Noscript, atom.Select, atom.Textarea}
	block   = []atom.Atom{atom.P, atom.Div, atom.Table, atom.Tr, atom.Section, atom.Article, atom.Header, atom.Footer, atom.Address, atom.Center, atom.Pre, atom.Hr,
		atom.H1, atom.H2, atom.H3, atom.H4, atom.H5, atom.H6, atom.Dl, atom.Dt, atom.Dd, atom.Figure, atom.Form, atom.Fieldset, atom.Main, atom.Nav, atom.Aside}
)

func attr(n *html.Node, name string) string {
	for _, a := range n.Attr {
		if a.Namespace == "" && a.Key == name {
			return a.Val
		}
	}
	return ""
}

func hidden(n *html.Node) bool {
	if slices.ContainsFunc(n.Attr, func(a html.Attribute) bool { return a.Key == "hidden" }) {
		return true
	}
	css := strings.ToLower(strings.Join(strings.Fields(attr(n, "style")), ""))
	return strings.Contains(css, "display:none") || strings.Contains(css, "visibility:hidden")
}

func (w *writer) children(n *html.Node, s style) {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		w.node(c, s)
	}
}

func (w *writer) node(n *html.Node, s style) {
	switch n.Type {
	case html.TextNode:
		w.text(n.Data, s)
		return
	case html.ElementNode:
	default:
		return
	}
	a := n.DataAtom
	if slices.Contains(skipped, a) || n.Namespace != "" || hidden(n) {
		return
	}
	switch a {
	case atom.Br:
		w.span(domain.BodySpan{Text: "\n"})
	case atom.Img:
		if alt := attr(n, "alt"); alt != "" {
			w.text(alt, s)
		}
	case atom.B, atom.Strong, atom.Th:
		s.strong = true
		w.children(n, s)
		if a == atom.Th {
			w.text(" ", s)
		}
	case atom.Td:
		w.children(n, s)
		w.text(" ", s)
	case atom.I, atom.Em:
		s.em = true
		w.children(n, s)
	case atom.A:
		if href := strings.TrimSpace(attr(n, "href")); domain.ValidLink(href) {
			s.href = href
		}
		w.children(n, s)
	case atom.Ul, atom.Ol:
		w.list(n, s)
	case atom.Blockquote:
		w.flush()
		if inner, ok := w.nested(); ok {
			inner.children(n, s)
			if found := inner.finish(); len(found) > 0 {
				w.blocks = append(w.blocks, domain.BodyBlock{Quote: found})
			}
			w.nodes = inner.nodes
			return
		}
		w.children(n, s)
		w.flush()
	default:
		if !slices.Contains(block, a) {
			w.children(n, s)
			return
		}
		w.flush()
		s.pre = s.pre || a == atom.Pre
		s.strong = s.strong || a >= atom.H1 && slices.Contains([]atom.Atom{atom.H1, atom.H2, atom.H3, atom.H4, atom.H5, atom.H6}, a)
		w.children(n, s)
		w.flush()
	}
}

// nested returns a writer for the blocks inside of one here, unless a paragraph
// with emphasis would be too deep there.
func (w *writer) nested() (*writer, bool) {
	// Its paragraph, an emphasis in another one, and the text.
	const needs = 4
	return &writer{level: w.level + 1, nodes: w.nodes}, w.level+1+needs <= domain.MaxBodyDepth
}

func (w *writer) list(n *html.Node, s style) {
	w.flush()
	if _, ok := w.nested(); !ok {
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			w.node(c, s)
			w.flush()
		}
		return
	}
	list := &domain.BodyList{Ordered: n.DataAtom == atom.Ol}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		inner, _ := w.nested()
		if c.DataAtom == atom.Li && !hidden(c) {
			inner.children(c, s)
		} else {
			inner.node(c, s)
		}
		if item := inner.finish(); len(item) > 0 {
			list.Items = append(list.Items, item)
		}
		w.nodes = inner.nodes
	}
	if len(list.Items) > 0 {
		w.blocks = append(w.blocks, domain.BodyBlock{List: list})
	}
}

// clean takes out what isn't text.
func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if r < ' ' && r != '\n' && r != '\t' || r == 0x7f {
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, "\uFFFD"))
}

func (w *writer) text(raw string, s style) {
	t := clean(raw)
	if !s.pre {
		words := strings.FieldsFunc(t, space)
		if len(words) == 0 {
			if t != "" && len(w.line) > 0 && !w.endsWithSpace() {
				w.span(domain.BodySpan{Text: " "})
			}
			return
		}
		joined := strings.Join(words, " ")
		if space(rune(t[0])) && len(w.line) > 0 && !w.endsWithSpace() {
			joined = " " + joined
		}
		if space(rune(t[len(t)-1])) {
			joined += " "
		}
		t = joined
	}
	if t == "" {
		return
	}
	span := domain.BodySpan{Text: t, Href: s.href}
	if s.em {
		span = domain.BodySpan{Emphasis: []domain.BodySpan{span}}
	}
	if s.strong {
		span = domain.BodySpan{Strong: true, Emphasis: []domain.BodySpan{span}}
	}
	w.span(span)
}

func space(r rune) bool { return r == ' ' || r == '\t' || r == '\n' }

func (w *writer) endsWithSpace() bool {
	t := spanText(w.line[len(w.line)-1:], false)
	return t != "" && space(rune(t[len(t)-1]))
}

func (w *writer) span(s domain.BodySpan) {
	w.nodes++
	// Short spans are joined; long ones aren't, as that copies them each time.
	if last := len(w.line) - 1; last >= 0 && len(w.line[last].Text) < 4096 && s.Emphasis == nil && s.Href == "" && w.line[last].Emphasis == nil && w.line[last].Href == "" {
		w.line[last].Text += s.Text
		return
	}
	w.line = append(w.line, s)
}

func (w *writer) flush() {
	if strings.TrimSpace(spanText(w.line, false)) != "" {
		w.nodes++
		w.blocks = append(w.blocks, domain.BodyBlock{Paragraph: w.line})
	}
	w.line = nil
}

func (w *writer) finish() []domain.BodyBlock {
	w.flush()
	return w.blocks
}

func spanText(spans []domain.BodySpan, links bool) string {
	var b strings.Builder
	for _, s := range spans {
		b.WriteString(s.Text)
		b.WriteString(spanText(s.Emphasis, links))
		if links && s.Href != "" && strings.TrimSpace(s.Text) != s.Href && "mailto:"+strings.TrimSpace(s.Text) != s.Href {
			b.WriteString(" (" + s.Href + ")")
		}
	}
	return b.String()
}

func indent(text, first, rest string) string {
	return first + strings.ReplaceAll(text, "\n", "\n"+rest)
}

func blockText(blocks []domain.BodyBlock) string {
	var parts []string
	for _, b := range blocks {
		switch {
		case b.List != nil:
			var items []string
			for i, item := range b.List.Items {
				mark := "- "
				if b.List.Ordered {
					mark = fmt.Sprintf("%d. ", i+1)
				}
				items = append(items, indent(blockText(item), mark, strings.Repeat(" ", len(mark))))
			}
			parts = append(parts, strings.Join(items, "\n"))
		case b.Quote != nil:
			parts = append(parts, indent(blockText(b.Quote), "> ", "> "))
		default:
			parts = append(parts, strings.TrimSpace(spanText(b.Paragraph, true)))
		}
	}
	return strings.Join(parts, "\n\n")
}
