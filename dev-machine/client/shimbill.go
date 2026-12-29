package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

// ledger is what routershim has billed, a SIMULATION of the router's charge
// records: each model round it hands on whole and each tool run it answers
// with a 200 and units. The loop cases compare the x_0g_trace of a loop's
// answer with what was billed meanwhile (contract 5.7: the sum of the calls).
type ledger struct {
	mu sync.Mutex
	// rounds counts the model rounds billed; each one's price comes from it,
	// so that every round costs something different and a sum that drops or
	// repeats one does not come out right.
	rounds                         int64
	modelIn, modelOut, modelTotal  int64
	toolCalls, toolCost, toolUnits map[string]int64
	lastModelID, lastProvider      string
	// models turns the model rounds' traces on (POST /shim/model-trace): off,
	// ordinary sealed answers are passed on as the broker gave them, so that
	// main's and the new gateway's agree in the compare passes; the loop cases
	// turn it on while they run.
	models atomic.Bool
}

// modelBill is the bill of the next model round: a request id, and its input
// and output costs in micro-USD.
func (l *ledger) modelBill(provider string) (id string, in, out int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.rounds++
	in, out = 3000+l.rounds, 7000+10*l.rounds
	l.modelIn += in
	l.modelOut += out
	l.modelTotal += in + out
	l.lastModelID, l.lastProvider = fmt.Sprintf("shim-m-%d", l.rounds), provider
	return l.lastModelID, in, out
}

// toolBill books a tool run's units and cost.
func (l *ledger) toolBill(tool string, units, cost int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.toolCost == nil {
		l.toolCalls, l.toolCost, l.toolUnits = map[string]int64{}, map[string]int64{}, map[string]int64{}
	}
	l.toolCalls[tool]++
	l.toolCost[tool] += cost
	l.toolUnits[tool] += units
}

// billed is what GET /shim/stats reports of the ledger.
type billed struct {
	ModelRounds        int64            `json:"model_rounds"`
	ModelInputCost     int64            `json:"model_input_cost"`
	ModelOutputCost    int64            `json:"model_output_cost"`
	ModelTotalCost     int64            `json:"model_total_cost"`
	ToolCalls          map[string]int64 `json:"tool_calls"` // billed tool runs
	ToolCost           map[string]int64 `json:"tool_cost"`
	ToolUnits          map[string]int64 `json:"tool_units"`
	LastModelRequestID string           `json:"last_model_request_id"`
	LastModelProvider  string           `json:"last_model_provider"`
	ModelTraces        bool             `json:"model_traces"` // on or off
}

func (l *ledger) read() billed {
	l.mu.Lock()
	defer l.mu.Unlock()
	b := billed{l.rounds, l.modelIn, l.modelOut, l.modelTotal, map[string]int64{}, map[string]int64{}, map[string]int64{}, l.lastModelID, l.lastProvider, l.models.Load()}
	for k, v := range l.toolCalls {
		b.ToolCalls[k] = v
	}
	for k, v := range l.toolCost {
		b.ToolCost[k] = v
	}
	for k, v := range l.toolUnits {
		b.ToolUnits[k] = v
	}
	return b
}

// since is what was billed between before and b.
func (b billed) since(before billed) billed {
	d := billed{
		ModelRounds:        b.ModelRounds - before.ModelRounds,
		ModelInputCost:     b.ModelInputCost - before.ModelInputCost,
		ModelOutputCost:    b.ModelOutputCost - before.ModelOutputCost,
		ModelTotalCost:     b.ModelTotalCost - before.ModelTotalCost,
		ToolCalls:          map[string]int64{},
		ToolCost:           map[string]int64{},
		ToolUnits:          map[string]int64{},
		LastModelRequestID: b.LastModelRequestID,
		LastModelProvider:  b.LastModelProvider,
		ModelTraces:        b.ModelTraces,
	}
	for k, v := range b.ToolCalls {
		if n := v - before.ToolCalls[k]; n != 0 {
			d.ToolCalls[k] = n
		}
	}
	for k, v := range b.ToolCost {
		if n := v - before.ToolCost[k]; n != 0 {
			d.ToolCost[k] = n
		}
	}
	for k, v := range b.ToolUnits {
		if n := v - before.ToolUnits[k]; n != 0 {
			d.ToolUnits[k] = n
		}
	}
	return d
}

// addModelTrace, while the ledger's model traces are on, gives a 200 of the
// model broker the router's x_0g_trace, a SIMULATED one billed in the ledger,
// where the router puts it on a sealed answer: at the top level of a whole
// one; in a chat stream, in the broker's final frame (_e2ee.final true, the
// router's IsE2EEFinalSealedSSELine), not the usage chunk; in a messages
// stream, in message_delta. The trace goes in as text before the frame's
// closing brace, so nothing else of the frame changes. A frame that does not
// end in a brace is passed on as it came, untraced. Unlike the router, which
// holds the frames back and bills a call once, it traces and bills every
// frame that matches: a messages stream with two message_delta frames would
// be billed twice, and the gateway, keeping one trace, would fail the check.
func addModelTrace(resp *http.Response, l *ledger, provider string) error {
	if resp.StatusCode != http.StatusOK || !l.models.Load() {
		return nil
	}
	trace := func() []byte {
		id, in, out := l.modelBill(provider)
		t, _ := json.Marshal(map[string]any{
			"request_id": id,
			"provider":   provider,
			"billing": map[string]string{
				"input_cost": strconv.FormatInt(in, 10), "output_cost": strconv.FormatInt(out, 10),
				"total_cost": strconv.FormatInt(in+out, 10), "currency": "usd",
			},
		})
		return t
	}
	if !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		const maxBody = 64 << 20 // past the gateway's 16 MiB a round
		body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
		resp.Body.Close()
		if err != nil {
			return err
		}
		if len(body) > maxBody {
			return errors.New("model answer over 64 MiB")
		}
		if out, ok := withTrace(body, trace); ok {
			body = out
		}
		resp.Body = io.NopCloser(bytes.NewReader(body))
		resp.ContentLength = int64(len(body))
		resp.Header.Set("Content-Length", strconv.Itoa(len(body)))
		return nil
	}
	messages := strings.HasSuffix(strings.TrimSuffix(resp.Request.URL.Path, "/"), "/messages")
	in := resp.Body
	pr, pw := io.Pipe()
	resp.Body = pr
	go func() {
		defer in.Close()
		sc := bufio.NewScanner(in)
		sc.Buffer(make([]byte, 64<<10), 32<<20)
		for sc.Scan() {
			line := sc.Bytes()
			if data, ok := bytes.CutPrefix(line, []byte("data:")); ok && wantsTrace(data, messages) {
				if out, ok := withTrace(append([]byte(nil), data...), trace); ok {
					line = append([]byte("data: "), bytes.TrimSpace(out)...)
				}
			}
			if _, err := pw.Write(append(append([]byte(nil), line...), '\n')); err != nil {
				return
			}
		}
		pw.CloseWithError(sc.Err())
	}()
	return nil
}

// wantsTrace reports whether an SSE data frame of a sealed stream is the one
// the router puts its trace in.
func wantsTrace(data []byte, messages bool) bool {
	var f struct {
		Type string `json:"type"`
		E2EE *struct {
			Final bool `json:"final"`
		} `json:"_e2ee"`
	}
	if json.Unmarshal(data, &f) != nil {
		return false
	}
	if messages {
		return f.Type == "message_delta"
	}
	return f.E2EE != nil && f.E2EE.Final
}

// withTrace is the JSON object frame with "x_0g_trace": trace() added before
// its closing brace; trace is called, and so billed, only when it can be.
func withTrace(frame []byte, trace func() []byte) ([]byte, bool) {
	b := bytes.TrimRight(frame, " \t\r\n")
	if len(b) < 2 || b[len(b)-1] != '}' || !json.Valid(b) {
		return nil, false
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(b, &obj) != nil {
		return nil, false
	}
	if _, ok := obj["x_0g_trace"]; ok {
		return nil, false // not twice
	}
	head := bytes.TrimRight(b[:len(b)-1], " \t\r\n")
	out := append([]byte(nil), head...)
	if len(obj) > 0 {
		out = append(out, ',')
	}
	out = append(append(append(out, `"x_0g_trace":`...), trace()...), '}')
	return out, true
}
