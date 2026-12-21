// Package domain defines the records, requests, operations, and errors
// shared by the CLI, the MCP server, and the service.
package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
)

type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Exit    int    `json:"exit_code"`
	// Detail keeps an underlying system error, such as a process start
	// failure, for diagnosis. Code and Message stay stable.
	Detail string `json:"detail,omitempty"`
}

func (e *Error) Error() string { return e.Message }

func E(code, message string, exit int) *Error {
	return &Error{Code: code, Message: message, Exit: exit}
}

// WithDetail returns a copy of e that records detail.
func (e *Error) WithDetail(detail string) *Error {
	c := *e
	c.Detail = detail
	return &c
}

func AsError(err error) *Error {
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	return E("internal_error", "An internal operation failed.", 1)
}

func Hash(v any) string {
	b, _ := json.Marshal(v)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}
