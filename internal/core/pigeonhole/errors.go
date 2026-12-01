package pigeonhole

import (
	"errors"
	"fmt"
)

// Code is the stable, machine-readable refusal vocabulary. The CLI and
// MCP surfaces prefix their error text with it, so a caller branches on the
// code rather than parsing prose.
type Code string

const (
	CodeInvalid   Code = "pigeonhole_invalid"
	CodeNotFound  Code = "pigeonhole_not_found"
	CodeConflict  Code = "pigeonhole_conflict"
	CodeWithdrawn Code = "pigeonhole_withdrawn"

	// Pigeonholes 002 traversal refusals. They are distinct on purpose:
	// a page cut by a limit, a thread cut by the depth bound, a thread
	// refused by the total traversal budget, and a malformed reply graph
	// are four different answers, and a caller must be able to tell them
	// apart.
	CodeMalformedHistory Code = "pigeonhole_malformed_history"
	CodeHistoryTooDeep   Code = "pigeonhole_history_too_deep"
	CodeHistoryTooLarge  Code = "pigeonhole_history_too_large"
)

// Error is a typed refusal. It is never used for a durable success.
type Error struct {
	Code   Code
	Detail string
}

func (e *Error) Error() string { return string(e.Code) + ": " + e.Detail }

// IsCode reports whether err is a typed refusal with the given code.
func IsCode(err error, code Code) bool {
	var refusal *Error
	return errors.As(err, &refusal) && refusal.Code == code
}

// CodeOf returns the typed code, or "" for a non-typed error.
func CodeOf(err error) Code {
	var refusal *Error
	if errors.As(err, &refusal) {
		return refusal.Code
	}
	return ""
}

func invalidf(format string, args ...interface{}) error {
	return &Error{Code: CodeInvalid, Detail: fmt.Sprintf(format, args...)}
}

func notFound(detail string) error {
	return &Error{Code: CodeNotFound, Detail: detail}
}

func conflict(detail string) error {
	return &Error{Code: CodeConflict, Detail: detail}
}

func withdrawn(detail string) error {
	return &Error{Code: CodeWithdrawn, Detail: detail}
}

func malformed(detail string) error {
	return &Error{Code: CodeMalformedHistory, Detail: detail}
}

func tooDeep(detail string) error {
	return &Error{Code: CodeHistoryTooDeep, Detail: detail}
}

func tooLarge(detail string) error {
	return &Error{Code: CodeHistoryTooLarge, Detail: detail}
}
