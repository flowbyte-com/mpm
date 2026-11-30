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
