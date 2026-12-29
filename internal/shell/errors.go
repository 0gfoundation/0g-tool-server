package shell

import (
	"encoding/json"
	"net/http"
	"strconv"
)

// apiError is an answer other than 200. It passes the router in the clear, so
// its text is fixed.
type apiError struct {
	status              int
	message, kind, code string
}

var (
	errEncryptionRequired = &apiError{http.StatusBadRequest, "The tool request must be encrypted, with a response binding.", "invalid_request_error", "encryption_required"}
	errInvalidInput       = &apiError{http.StatusBadRequest, "The tool request is invalid.", "invalid_request_error", "invalid_tool_input"}
	errQueryEmpty         = &apiError{http.StatusBadRequest, "Nothing is left to search for after redaction.", "invalid_request_error", "query_empty_after_redaction"}
	errUnknownTool        = &apiError{http.StatusNotFound, "Unknown tool.", "invalid_request_error", "unknown_tool"}
	errNotFound           = &apiError{http.StatusNotFound, "Not found.", "invalid_request_error", "not_found"}
	errRequestTimeout     = &apiError{http.StatusRequestTimeout, "The request body did not arrive in time.", "invalid_request_error", "request_timeout"}
	// The router and the gateway know this one by the start of its message.
	errKeyMismatch   = &apiError{http.StatusConflict, "e2ee_key_mismatch: the encryption key has changed; fetch the quote and encrypt again.", "invalid_request_error", "e2ee_key_mismatch"}
	errBusy          = &apiError{http.StatusTooManyRequests, "The tool is busy. Try again later.", "rate_limit_error", "tool_busy"}
	errBackendFailed = &apiError{http.StatusBadGateway, "The tool backend failed.", "api_error", "tool_backend_failed"}

	// backendErrors are the errors of tool-server that are passed on. Any other
	// is its own failure, and so is one of these with another status.
	backendErrors = map[string]*apiError{
		errInvalidInput.code: errInvalidInput,
		errQueryEmpty.code:   errQueryEmpty,
		errBusy.code:         errBusy,
	}
)

func writeError(w http.ResponseWriter, e *apiError) {
	if e == errBusy {
		w.Header().Set("Retry-After", "1")
		w.Header().Set("ZG-Failure-Source", "upstream")
	}
	body, _ := json.Marshal(map[string]any{"error": map[string]string{"message": e.message, "type": e.kind, "code": e.code}})
	writeJSON(w, e.status, body)
}

func writeJSON(w http.ResponseWriter, status int, body []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	w.Write(body) // if the caller is gone there is nothing to do
}
