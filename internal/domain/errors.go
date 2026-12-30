// SPDX-License-Identifier: Apache-2.0

// Package domain holds Uplink's types, its rules and the ports that adapters
// implement. It depends on the standard library alone.
package domain

import (
	"errors"
	"fmt"
)

// The refusals. Their texts, and those wrapped around them, are safe to show.
var (
	ErrInvalid              = errors.New("the request is invalid")
	ErrConfirmationRequired = errors.New("each confirmation of the request must be true")
	ErrUnauthenticated      = errors.New("sign in first")
	ErrPermissionDenied     = errors.New("you may not do this")
	ErrSensitiveDowngrade   = errors.New("a sensitive mailbox stays sensitive")
	// ErrAuthorizationRequired is the same whatever is wrong with the authorization.
	ErrAuthorizationRequired = errors.New("the agent has no active authorization with this ID for this mailbox and sender")
	ErrOutsideAuthorization  = errors.New("the authorization doesn't cover this message")
	ErrAuthorizationConflict = errors.New("expected_authorization_revision is not the current one")
	ErrNotFound              = errors.New("not found")
	ErrRevisionConflict      = errors.New("expected_revision is not the current revision")
	ErrSnapshotConflict      = errors.New("expected_snapshot_hash is not the current one")
	// ErrConsentConflict means that something that the person agreed to has changed.
	ErrConsentConflict     = errors.New("what the preview showed has changed; read a new one")
	ErrStateConflict       = errors.New("not possible in the current state")
	ErrIdempotencyConflict = errors.New("the key was used for another request")
	// ErrCursorExpired means that events after the cursor may be gone.
	ErrCursorExpired  = errors.New("the cursor is too old; read the lists again")
	ErrAddressInUse   = errors.New("the address is active on another mailbox")
	ErrQuotaExhausted = errors.New("the sending limit is reached")
	// ErrUnavailable is for what a caller with the right to it can't get now.
	ErrUnavailable = errors.New("not available now")
	// ErrDirectoryUnavailable is when it isn't known completely who may read a mailbox.
	ErrDirectoryUnavailable = errors.New("who can read the mailbox isn't completely known now")
	ErrProviderUnavailable  = errors.New("the inbox can't be read now")
	// ErrKeysPending means that the issuer's keys aren't here yet.
	ErrKeysPending = errors.New("sign-in is not ready yet")
	// ErrUnsupported is an adapter without the capability. It never counts as
	// verified.
	ErrUnsupported = errors.New("the provider can't do this")
)

// FieldError is an ErrInvalid about one field. Reason never repeats the value.
type FieldError struct {
	Field  string
	Reason string
}

func (e *FieldError) Error() string { return e.Field + ": " + e.Reason }

// Unwrap makes it an ErrInvalid.
func (e *FieldError) Unwrap() error { return ErrInvalid }

// Invalid returns a FieldError.
func Invalid(field, format string, args ...any) error {
	return &FieldError{Field: field, Reason: fmt.Sprintf(format, args...)}
}

// CheckRevision compares the revision that a caller has read with the current one.
func CheckRevision(expected, current int64) error {
	switch {
	case expected < 1:
		return Invalid("expected_revision", "it is required")
	case expected != current:
		return ErrRevisionConflict
	}
	return nil
}
