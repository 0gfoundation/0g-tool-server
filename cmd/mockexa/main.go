// Command mockexa stands in for the Exa API in tests. It must never see real
// queries: it keeps the last request bodies and serves them to anyone.
//
//	POST /search                         answers according to the mode
//	POST /contents                       the same, for a page
//	POST /mock/mode?mode=M[&times=N]     sets the mode, for N requests or for good
//	GET  /mock/requests                  the last requests, oldest first
//	POST /mock/reset                     forgets the requests, back to mode ok
//
// Modes: ok, empty, prohibited (403 for the content), 429, 500, timeout (no
// answer until the caller gives up). For a page, empty is one without text, and
// there is one more mode: unavailable, a page that Exa cannot open. A search
// answers that mode like ok.
// With mode 429, &retry_after=S also sends a Retry-After header.
package main

import (
	"encoding/json"
	"io"
	"log"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"
)

const keepRequests = 100

const okBody = `{"requestId":"mock","results":[
{"title":"Mock result 1","url":"https://example.com/1","publishedDate":"2026-09-30T00:00:00.000Z","highlights":["First excerpt.","Second excerpt."]},
{"title":"Mock result 2","url":"https://example.com/2","highlights":["Another excerpt."]}
],"costDollars":{"total":0.007}}`

// pageBody is the answer for a page; link is JSON.
func pageBody(link, text string) string {
	return `{"requestId":"mock","results":[{"id":` + link + `,"url":` + link + `,"title":"Mock page","text":"` + text + `"}],` +
		`"statuses":[{"id":` + link + `,"status":"success","source":"cached"}],"costDollars":{"total":0.001}}`
}

type recorded struct {
	Header http.Header `json:"header"`
	Body   string      `json:"body"`
}

type mock struct {
	mu         sync.Mutex
	mode       string
	times      int // requests left in mode; 0 means no limit
	retryAfter string
	requests   []recorded
}

func newMock() http.Handler {
	m := &mock{mode: "ok"}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /search", func(w http.ResponseWriter, r *http.Request) {
		m.answer(w, r, func(mode string, _ []byte) string {
			if mode == "empty" {
				return `{"requestId":"mock","results":[]}`
			}
			return okBody
		})
	})
	mux.HandleFunc("POST /contents", func(w http.ResponseWriter, r *http.Request) {
		m.answer(w, r, func(mode string, body []byte) string {
			var req struct {
				URLs []string `json:"urls"`
			}
			if json.Unmarshal(body, &req) != nil || len(req.URLs) != 1 {
				req.URLs = []string{""}
			}
			link, _ := json.Marshal(req.URLs[0])
			switch mode {
			case "empty":
				return pageBody(string(link), "")
			case "unavailable":
				return `{"requestId":"mock","results":[],"statuses":[{"id":` + string(link) +
					`,"status":"error","error":{"httpStatusCode":404,"tag":"CRAWL_NOT_FOUND"}}],"costDollars":{"total":0}}`
			}
			return pageBody(string(link), "Text of the mock page.")
		})
	})
	mux.HandleFunc("POST /mock/mode", m.setMode)
	mux.HandleFunc("GET /mock/requests", m.list)
	mux.HandleFunc("POST /mock/reset", m.reset)
	return mux
}

// answer records a request and answers it. success gives the body of a 200.
func (m *mock) answer(w http.ResponseWriter, r *http.Request, success func(mode string, body []byte) string) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		http.Error(w, "cannot read body", http.StatusBadRequest)
		return
	}
	mode, retryAfter := m.record(r.Header, body)

	w.Header().Set("Content-Type", "application/json")
	switch mode {
	case "429":
		if retryAfter != "" {
			w.Header().Set("Retry-After", retryAfter)
		}
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write(body) // an error that echoes the query must not leak it
	case "prohibited":
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": string(body), "tag": "PROHIBITED_CONTENT"})
	case "500":
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write(body)
	case "timeout":
		select {
		case <-r.Context().Done():
		case <-time.After(time.Minute):
		}
	default:
		_, _ = io.WriteString(w, success(mode, body))
	}
}

// record stores a request and returns how to answer it.
func (m *mock) record(h http.Header, body []byte) (mode, retryAfter string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	h = h.Clone()
	if h.Get("X-Api-Key") != "" {
		h.Set("X-Api-Key", "(set)") // in case someone uses a real one
	}
	m.requests = append(m.requests, recorded{h, string(body)})
	if n := len(m.requests); n > keepRequests {
		m.requests = m.requests[n-keepRequests:]
	}
	mode, retryAfter = m.mode, m.retryAfter
	if m.times > 0 {
		if m.times--; m.times == 0 {
			m.mode = "ok"
		}
	}
	return mode, retryAfter
}

func (m *mock) setMode(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	mode, times := q.Get("mode"), 0
	switch mode {
	case "ok", "empty", "unavailable", "prohibited", "429", "500", "timeout":
	default:
		http.Error(w, "unknown mode", http.StatusBadRequest)
		return
	}
	if v := q.Get("times"); v != "" {
		var err error
		if times, err = strconv.Atoi(v); err != nil || times < 1 {
			http.Error(w, "times must be a positive number", http.StatusBadRequest)
			return
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.mode, m.times, m.retryAfter = mode, times, q.Get("retry_after")
	w.WriteHeader(http.StatusNoContent)
}

func (m *mock) list(w http.ResponseWriter, _ *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(append([]recorded{}, m.requests...))
}

func (m *mock) reset(w http.ResponseWriter, _ *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.mode, m.times, m.retryAfter, m.requests = "ok", 0, "", nil
	w.WriteHeader(http.StatusNoContent)
}

func main() {
	addr := os.Getenv("LISTEN_ADDR")
	if addr == "" {
		addr = ":8080"
	}
	srv := &http.Server{Addr: addr, Handler: newMock(), ReadHeaderTimeout: 5 * time.Second}
	log.Fatal(srv.ListenAndServe())
}
