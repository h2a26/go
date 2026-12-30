// Package apperr gives domain and application code a way to say what went wrong
// without knowing about gRPC or HTTP (conventions §5). Transport adapters map a Kind to
// a status code and carry Reason as ErrorInfo.reason, which clients rely on, so reasons
// are stable SCREAMING_SNAKE_CASE strings documented in each service's TSD.
package apperr

import (
	"errors"
	"fmt"
)

// Kind classifies an error by what the caller should do about it.
type Kind uint8

// Kinds, mirroring the conventions' error table.
const (
	Internal           Kind = iota // a bug or an unexpected failure: do not retry blindly
	Invalid                        // the request is malformed: do not retry
	NotFound                       // no such resource, or not the caller's (conventions §5.1)
	FailedPrecondition             // illegal transition or stale version: re-read and decide
	AlreadyExists                  // duplicate create
	Unavailable                    // a dependency is down or overloaded: retry if idempotent
	Unauthenticated
	PermissionDenied
)

var kindNames = [...]string{"INTERNAL", "INVALID", "NOT_FOUND", "FAILED_PRECONDITION", "ALREADY_EXISTS", "UNAVAILABLE", "UNAUTHENTICATED", "PERMISSION_DENIED"}

func (k Kind) String() string {
	if int(k) < len(kindNames) {
		return kindNames[k]
	}
	return fmt.Sprintf("Kind(%d)", k)
}

// Error is a classified error with a stable reason.
type Error struct {
	Kind   Kind
	Reason string // stable, e.g. ILLEGAL_TRANSITION
	Msg    string // for humans and logs; never shown to end users verbatim
	Err    error  // cause, if any
}

func (e *Error) Error() string {
	s := e.Kind.String()
	if e.Reason != "" {
		s += " " + e.Reason
	}
	if e.Msg != "" {
		s += ": " + e.Msg
	}
	if e.Err != nil {
		s += ": " + e.Err.Error()
	}
	return s
}

func (e *Error) Unwrap() error { return e.Err }

// Is matches another *Error with the same kind and reason, so callers can write
// errors.Is(err, domain.ErrIllegalTransition).
func (e *Error) Is(target error) bool {
	t, ok := target.(*Error)
	return ok && t.Kind == e.Kind && t.Reason == e.Reason
}

// New returns a classified error.
func New(kind Kind, reason, msg string) *Error { return &Error{Kind: kind, Reason: reason, Msg: msg} }

// Wrap classifies a cause.
func Wrap(kind Kind, reason string, err error) *Error {
	return &Error{Kind: kind, Reason: reason, Err: err}
}

// With returns a copy of e with a message, for sentinel errors that need detail.
func (e *Error) With(format string, args ...any) *Error {
	c := *e
	c.Msg = fmt.Sprintf(format, args...)
	return &c
}

// KindOf returns the kind of the first *Error in err's chain, or Internal.
func KindOf(err error) Kind {
	if e, ok := errors.AsType[*Error](err); ok {
		return e.Kind
	}
	return Internal
}

// ReasonOf returns the reason of the first *Error in err's chain, or "".
func ReasonOf(err error) string {
	if e, ok := errors.AsType[*Error](err); ok {
		return e.Reason
	}
	return ""
}
