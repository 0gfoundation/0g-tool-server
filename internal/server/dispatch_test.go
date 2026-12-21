package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/0gfoundation/0g-tool-server/internal/redact"
	"github.com/0gfoundation/0g-tool-server/internal/tool"
)

type fakeTool struct {
	name string
	max  int
	run  func(json.RawMessage) (tool.Result, error)
}

func (f fakeTool) Name() string             { return f.name }
func (f fakeTool) MaxInput() int            { return f.max }
func (fakeTool) MaxDuration() time.Duration { return time.Second }
func (f fakeTool) Run(_ context.Context, in json.RawMessage) (tool.Result, error) {
	return f.run(in)
}

func TestDispatch(t *testing.T) {
	echo := func(in json.RawMessage) (tool.Result, error) { return tool.Result{Output: in, Units: 3}, nil }
	redacted := tool.Result{Units: 7, Redactions: []redact.Redaction{{Type: redact.Email, Count: 2}}}
	tools := []tool.Tool{
		fakeTool{"small", 10, echo},
		fakeTool{"large", 200, echo},
		fakeTool{"known-error", 200, func(json.RawMessage) (tool.Result, error) {
			return redacted, &tool.Error{Status: 418, Message: "M", Type: "T", Code: "C", Reason: "R"}
		}},
		fakeTool{"other-error", 200, func(json.RawMessage) (tool.Result, error) {
			return redacted, errors.New(marker)
		}},
	}
	str := func(n int) string { return `"` + strings.Repeat("x", n-2) + `"` } // n bytes of JSON
	const failed = `{"error":{"message":"The tool backend failed.","type":"api_error","code":"tool_backend_failed"}}`
	const invalid = `{"error":{"message":"The tool input is invalid.","type":"invalid_request_error","code":"invalid_tool_input"}}`
	const none, two = `{}`, `{"email":2}`
	for _, c := range []struct {
		name, model, input string
		status             int
		body               string
		tool, reason       string
		units              float64
		redactions         string
	}{
		{"at its limit", "small", str(10), 200, `{"model":"small","output":` + str(10) + `,"usage":{"units":3}}`, "small", "", 3, none},
		{"over its limit", "small", str(11), 400, invalid, "small", "", 0, none},
		{"another limit", "large", str(11), 200, `{"model":"large","output":` + str(11) + `,"usage":{"units":3}}`, "large", "", 3, none},
		{"over every limit", "large", str(201), 400, invalid, "", "", 0, none},
		{"known error", "known-error", "1", 418, `{"error":{"message":"M","type":"T","code":"C"}}`, "known-error", "R", 0, two},
		{"other error", "other-error", "1", 502, failed, "other-error", "unexpected error", 0, two},
	} {
		t.Run(c.name, func(t *testing.T) {
			var log bytes.Buffer
			w := httptest.NewRecorder()
			New(slog.New(slog.NewJSONHandler(&log, nil)), tools...).ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/tools/run",
				strings.NewReader(`{"model":"`+c.model+`","input":`+c.input+`}`)))
			if body := strings.TrimSpace(w.Body.String()); w.Code != c.status || body != c.body {
				t.Errorf("response = %d %s\nwant       %d %s", w.Code, body, c.status, c.body)
			}
			line := logged(t, log.String())
			got, ok := line["redactions"]
			if !ok {
				got = map[string]any{} // slog leaves out an empty group
			}
			if line["tool"] != c.tool || line["reason"] != c.reason || line["units"] != c.units || mustJSON(got) != c.redactions {
				t.Errorf("log = %s", &log)
			}
			if strings.Contains(log.String()+w.Body.String(), marker) {
				t.Error("the text of an error leaked")
			}
		})
	}
}
