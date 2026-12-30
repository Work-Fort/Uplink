// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"fmt"
	"slices"
	"strings"
	"text/tabwriter"
	"time"
	"unicode"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	uplinkv1 "github.com/Work-Fort/Proto/gen/go/workfort/uplink/v1"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// page is what a person reads. Everything on it is cleaned: mail comes from
// strangers, who could otherwise write to the terminal as they like.
type page struct{ strings.Builder }

// inLine makes text fit in one line, without control and direction characters.
func inLine(s string) string {
	return strings.Join(strings.Fields(Plain(s)), " ")
}

// Plain keeps the lines of text, but no control and direction characters.
func Plain(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			return r
		case r == '\r', unicode.Is(unicode.Bidi_Control, r):
			return -1
		case unicode.IsControl(r), r == unicode.ReplacementChar:
			return unicode.ReplacementChar
		}
		return r
	}, s)
}

func (p *page) line(format string, args ...any) {
	_, _ = fmt.Fprintf(p, format+"\n", args...) // a Builder takes everything
}

// table writes rows below their heads.
func (p *page) table(none string, heads []string, rows [][]string) {
	if len(rows) == 0 {
		p.line("%s", none)
		return
	}
	w := tabwriter.NewWriter(p, 0, 0, 2, ' ', 0)
	for _, row := range append([][]string{heads}, rows...) {
		cells := make([]string, len(row))
		for i, cell := range row {
			if cells[i] = inLine(cell); cells[i] == "" {
				cells[i] = "-"
			}
		}
		_, _ = fmt.Fprintln(w, strings.Join(cells, "\t")) // a Builder takes everything
	}
	_ = w.Flush()
}

// facts writes pairs of a name and a value, without those that are empty.
func (p *page) facts(pairs ...string) {
	w := tabwriter.NewWriter(p, 0, 0, 2, ' ', 0)
	for pair := range slices.Chunk(pairs, 2) {
		if value := inLine(pair[1]); value != "" {
			_, _ = fmt.Fprintf(w, "%s:\t%s\n", pair[0], value)
		}
	}
	_ = w.Flush()
}

func (p *page) next(flag, token string) {
	if token != "" {
		p.line("\nMore: add %s %s", flag, inLine(token))
	}
}

func (p *page) text(s string) {
	if s = strings.TrimRight(Plain(s), "\n"); s != "" {
		p.line("\n%s", s)
	}
}

func (p *page) files(l []*uplinkv1.AttachmentRef) {
	if len(l) == 0 {
		return
	}
	var rows [][]string
	for _, a := range l {
		size := bytesOf(a.SizeBytes)
		if a.Removed {
			size = "removed"
		}
		rows = append(rows, []string{a.Id, a.Filename, a.MediaType, size})
	}
	p.line("")
	p.table("", []string{"ATTACHMENT", "NAME", "TYPE", "SIZE"}, rows)
}

func bytesOf(n int64) string {
	size, unit := float64(n), 0
	for units := []string{"B", "KiB", "MiB", "GiB", "TiB"}; ; unit++ {
		if size < 1024 || unit == len(units)-1 {
			if unit == 0 {
				return fmt.Sprintf("%d B", n)
			}
			return fmt.Sprintf("%.1f %s", size, units[unit])
		}
		size /= 1024
	}
}

func when(t *timestamppb.Timestamp) string {
	if t == nil {
		return ""
	}
	return t.AsTime().Format(time.RFC3339)
}

func yes(v bool) string {
	if v {
		return "yes"
	}
	return "no"
}

// orNone writes an optional number.
func orNone[N int32 | int64](n *N) string {
	if n == nil {
		return "none"
	}
	return fmt.Sprint(*n)
}

func address(a *uplinkv1.EmailAddress) string {
	switch {
	case a == nil:
		return ""
	case a.DisplayName == "":
		return a.Address
	}
	return a.DisplayName + " <" + a.Address + ">"
}

func addressList(l []*uplinkv1.EmailAddress) string {
	var out []string
	for _, a := range l {
		out = append(out, address(a))
	}
	return strings.Join(out, ", ")
}

func actor(a *commonv1.ActorRef) string {
	if a == nil {
		return ""
	}
	return a.Kind + ":" + a.Id + a.Subject
}

// prefixOf is what the names of an enum begin with.
func prefixOf(d protoreflect.EnumDescriptor) string {
	return strings.TrimSuffix(string(d.Values().ByNumber(0).Name()), "UNSPECIFIED")
}

// word is an enum value as the commands write it, such as "pending_review".
func word(e protoreflect.Enum) string {
	v := e.Descriptor().Values().ByNumber(e.Number())
	if v == nil {
		return fmt.Sprint(e.Number()) // newer than this command
	}
	if v.Number() == 0 {
		return ""
	}
	return strings.ToLower(strings.TrimPrefix(string(v.Name()), prefixOf(e.Descriptor())))
}

func words(d protoreflect.EnumDescriptor) (out []string) {
	for i := range d.Values().Len() {
		if v := d.Values().Get(i); v.Number() != 0 {
			out = append(out, strings.ToLower(strings.TrimPrefix(string(v.Name()), prefixOf(d))))
		}
	}
	return out
}

// parse reads a word of an enum from a flag. "" is nil.
func parse[E interface {
	~int32
	protoreflect.Enum
}](flag, s string) (*E, error) {
	if s == "" {
		return nil, nil
	}
	var zero E
	d := zero.Descriptor()
	name := prefixOf(d) + strings.ToUpper(strings.ReplaceAll(s, "-", "_"))
	v := d.Values().ByName(protoreflect.Name(name))
	if v == nil || v.Number() == 0 {
		return nil, fmt.Errorf("--%s must be one of %s", flag, strings.Join(words(d), ", "))
	}
	out := E(v.Number())
	return &out, nil
}

// choices names the words of an enum for the help of a flag.
func choices(e protoreflect.Enum) string { return strings.Join(words(e.Descriptor()), ", ") }
