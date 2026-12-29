package shell

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/0gfoundation/0g-pc-e2ee/protocol/wire"
)

const (
	healthTimeout  = 2 * time.Second
	maxResult      = 700 << 10
	maxErrorResult = 64 << 10
)

// backend calls tool-server.
type backend struct {
	url     string
	client  *http.Client
	timeout time.Duration
}

func newBackend(url string) *backend {
	return &backend{url: url, timeout: 50 * time.Second, client: &http.Client{
		Transport: &http.Transport{ // no proxy
			MaxIdleConnsPerHost: maxCalls,
			// Below the minute after which tool-server closes one, so that no
			// call meets a connection that is just being closed.
			IdleConnTimeout: 30 * time.Second,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (b *backend) healthy(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, healthTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, b.url+"/healthz", nil)
	if err != nil {
		return false
	}
	resp, err := b.client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<10)) // so that the connection can be used again
	return resp.StatusCode == http.StatusOK
}

// result is what a tool returned.
type result struct {
	output json.RawMessage
	units  int64
}

// run has tool-server run tool. The request is made anew from what was checked:
// other members came in the clear, and could say who is calling. It has a
// Content-Length, since tool-server takes few requests without one.
func (b *backend) run(ctx context.Context, tool string, input json.RawMessage) (*result, *apiError, string) {
	payload, err := json.Marshal(struct {
		Tool  string          `json:"tool"`
		Input json.RawMessage `json:"input"`
	}{tool, input})
	if err != nil {
		return nil, errBackendFailed, "cannot encode the call"
	}
	ctx, cancel := context.WithTimeout(ctx, b.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.url+"/tools/run", bytes.NewReader(payload))
	if err != nil {
		return nil, errBackendFailed, "cannot encode the call"
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := b.client.Do(req)
	if err != nil {
		return nil, errBackendFailed, failure(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		var reply struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, maxErrorResult))
		if err == nil && json.Unmarshal(body, &reply) == nil {
			if e := backendErrors[reply.Error.Code]; e != nil && e.status == resp.StatusCode {
				return nil, e, "from tool-server"
			}
		}
		return nil, errBackendFailed, "tool-server failed"
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResult+1))
	if err != nil {
		return nil, errBackendFailed, failure(err)
	}
	if len(body) > maxResult {
		return nil, errBackendFailed, "result too large"
	}
	res := checkResult(tool, body)
	if res == nil {
		return nil, errBackendFailed, "invalid result"
	}
	return res, nil, ""
}

// checkResult returns nil for a result that is not of tool or has no valid count
// of units. The router charges for the units.
func checkResult(tool string, body []byte) *result {
	// Maps, because a struct would also take a name in another case.
	var reply, usage, output map[string]json.RawMessage
	if json.Unmarshal(body, &reply) != nil {
		return nil
	}
	if name, err := wire.ToolName(reply); err != nil || name != tool {
		return nil
	}
	var units *int64
	if json.Unmarshal(reply["usage"], &usage) != nil || json.Unmarshal(usage["units"], &units) != nil ||
		units == nil || *units < 0 || *units > maxUnits[tool] {
		return nil
	}
	if json.Unmarshal(reply["output"], &output) != nil || output == nil {
		return nil
	}
	return &result{output: reply["output"], units: *units}
}

// failure names what went wrong. The error itself can quote what was received.
func failure(err error) string {
	var op *net.OpError
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "tool-server timed out"
	case errors.As(err, &op) && op.Op == "dial":
		return "cannot connect to tool-server"
	}
	return "no answer from tool-server"
}
