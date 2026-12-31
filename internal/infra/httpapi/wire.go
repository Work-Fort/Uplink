// SPDX-License-Identifier: Apache-2.0

package httpapi

import (
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Work-Fort/Uplink/internal/domain"
)

// readBody decodes a request strictly: an unknown field, an enum value that
// Uplink doesn't know, and UNSPECIFIED are refused. A route with a body has no
// query parameters.
func readBody(r *http.Request, m proto.Message) error {
	if err := noQuery(r); err != nil {
		return err
	}
	// Web pages of other origins can't send this type without a preflight.
	if kind, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || kind != "application/json" {
		return domain.Invalid("body", "it must be application/json")
	}
	body, err := io.ReadAll(r.Body)
	var large *http.MaxBytesError
	if errors.As(err, &large) {
		return domain.Invalid("body", "it is larger than %d bytes", large.Limit)
	} else if err != nil {
		return domain.Invalid("body", "it could not be read")
	}
	if err := (protojson.UnmarshalOptions{DiscardUnknown: false}).Unmarshal(body, m); err != nil {
		// The cause quotes the request, which can have a secret in the wrong place.
		return domain.Invalid("body", "it is no %s: a field, a value or its type is unknown", m.ProtoReflect().Descriptor().Name())
	}
	// The contract has rich text, which isn't supported here: refused rather than lost.
	if rich, ok := m.(interface{ GetBodyHtml() string }); ok && rich.GetBodyHtml() != "" {
		return domain.Invalid("body_html", "it is not supported")
	}
	return checkEnums("", m.ProtoReflect())
}

// checkEnums refuses enum values that the contract doesn't have, which ProtoJSON
// lets through as numbers, and the zero value wherever it can be seen: a field
// that isn't optional is required.
func checkEnums(at string, m protoreflect.Message) error {
	fields := m.Descriptor().Fields()
	for i := range fields.Len() {
		f := fields.Get(i)
		name := at + string(f.Name())
		if f.IsMap() || f.HasPresence() && !m.Has(f) {
			continue // no request has enums in a map
		}
		var values []protoreflect.Value
		if f.IsList() {
			for list, i := m.Get(f).List(), 0; i < list.Len(); i++ {
				values = append(values, list.Get(i))
			}
		} else {
			values = []protoreflect.Value{m.Get(f)}
		}
		for _, v := range values {
			if f.Enum() != nil {
				if v.Enum() == 0 {
					return domain.Invalid(name, "it is required")
				}
				if f.Enum().Values().ByNumber(v.Enum()) == nil {
					return domain.Invalid(name, "the value is unknown")
				}
			} else if f.Message() != nil && f.Message().ParentFile().Package() != "google.protobuf" {
				if err := checkEnums(name+".", v.Message()); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func noQuery(r *http.Request) error {
	if r.URL.RawQuery != "" {
		return domain.Invalid("query", "this call has no query parameters")
	}
	return nil
}

// readQuery decodes query parameters into a message with the same strictness.
func readQuery(r *http.Request, m proto.Message) error {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return domain.Invalid("query", "it can't be read")
	}
	msg := m.ProtoReflect()
	for name, values := range query {
		f := msg.Descriptor().Fields().ByName(protoreflect.Name(name))
		if f == nil || f.IsList() || f.IsMap() {
			return domain.Invalid("query", "a parameter is unknown")
		}
		if len(values) != 1 {
			return domain.Invalid(name, "it is there more than once")
		}
		v, ok := queryValue(f, values[0])
		if !ok {
			return domain.Invalid(name, "the value can't be read")
		}
		msg.Set(f, v)
	}
	return checkEnums("", msg)
}

func queryValue(f protoreflect.FieldDescriptor, s string) (v protoreflect.Value, ok bool) {
	var err error
	switch f.Kind() {
	case protoreflect.StringKind:
		return protoreflect.ValueOfString(s), true
	case protoreflect.BoolKind:
		return protoreflect.ValueOfBool(s == "true"), s == "true" || s == "false"
	case protoreflect.Int32Kind:
		var n int64
		n, err = strconv.ParseInt(s, 10, 32)
		v = protoreflect.ValueOfInt32(int32(n)) //nolint:gosec // was parsed as one
	case protoreflect.Uint32Kind:
		var n uint64
		n, err = strconv.ParseUint(s, 10, 32)
		v = protoreflect.ValueOfUint32(uint32(n)) //nolint:gosec // was parsed as one
	case protoreflect.Int64Kind:
		var n int64
		n, err = strconv.ParseInt(s, 10, 64)
		v = protoreflect.ValueOfInt64(n)
	case protoreflect.EnumKind:
		value := f.Enum().Values().ByName(protoreflect.Name(s)) // its full name only
		if value == nil {
			return v, false
		}
		return protoreflect.ValueOfEnum(value.Number()), true
	default:
		return v, false
	}
	return v, err == nil
}

// enum turns a name of the domain into the value of the contract, and back.
// prefix is what the contract puts before every name.
func enum[E ~int32](values map[string]int32, prefix, name string) E { return E(values[prefix+name]) }

func enumName[S ~string](v interface{ String() string }, prefix string) S {
	return S(strings.TrimPrefix(v.String(), prefix))
}

func stamp(t time.Time) *timestamppb.Timestamp {
	if t.IsZero() {
		return nil
	}
	return timestamppb.New(t)
}
