// Package tool defines what a tool is and how it fails. It holds no tool: each
// has a package of its own, and cmd/tool-server lists them.
package tool

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/0gfoundation/0g-tool-server/internal/redact"
)

// Tool is one tool that the server can run.
type Tool interface {
	// Name is the "tool" of a request and its response.
	Name() string
	// MaxInput is the largest "input" in bytes, as JSON.
	MaxInput() int
	// MaxDuration is the longest Run can take, waiting and retries included.
	// The server's timeouts are built on it.
	MaxDuration() time.Duration
	// Run checks the input and runs the tool. input is nil when the request has
	// none. An error should be an *Error; the server answers any other with a
	// 502 and does not log its text. With an error, only Result.Redactions is
	// used.
	Run(ctx context.Context, input json.RawMessage) (Result, error)
}

// Result is the outcome of a run.
type Result struct {
	Output any // the "output" of the response
	Units  int // the "usage.units" of the response
	// Redactions is only for the log and may be empty. Set it on failure too.
	Redactions []redact.Redaction
}

// Error is a failure as the caller sees it, plus a reason for the log. All of
// it is fixed text or a status code, never anything a caller or an upstream
// sent: errors can pass through the router in the clear.
type Error struct {
	Status  int    `json:"-"`
	Message string `json:"message"`
	Type    string `json:"type"`
	Code    string `json:"code"`
	Reason  string `json:"-"` // only logged; may be empty
}

func (e *Error) Error() string {
	if e.Reason == "" {
		return e.Code
	}
	return e.Code + ": " + e.Reason
}

// InvalidInput is the error for input that the tool or its backend refuses.
func InvalidInput(reason string) *Error {
	return &Error{http.StatusBadRequest, "The tool input is invalid.", "invalid_request_error", "invalid_tool_input", reason}
}

// BackendFailed is the error for a failure that is not the caller's fault. The
// router counts it against this server.
func BackendFailed(reason string) *Error {
	return &Error{http.StatusBadGateway, "The tool backend failed.", "api_error", "tool_backend_failed", reason}
}

// Busy is the error for a request that got no turn in time. The router does not
// count it against this server: one caller sending slow files could otherwise
// take the tool away from all.
func Busy(reason string) *Error {
	return &Error{http.StatusTooManyRequests, "The tool is busy. Try again later.", "rate_limit_error", "tool_busy", reason}
}
