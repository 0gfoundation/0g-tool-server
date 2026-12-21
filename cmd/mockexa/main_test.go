package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMock(t *testing.T) {
	h := newMock()
	call := func(method, path, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
		if w.Code != want {
			t.Errorf("%s %s = %d %s, want %d", method, path, w.Code, w.Body, want)
		}
		return w
	}
	if b := call("POST", "/search", "first", 200).Body.String(); !strings.Contains(b, "Mock result 1") {
		t.Errorf("ok body = %s", b)
	}
	call("POST", "/mock/mode?mode=429&times=2&retry_after=1", "", 204)
	if ra := call("POST", "/search", "", 429).Header().Get("Retry-After"); ra != "1" {
		t.Errorf("Retry-After = %q", ra)
	}
	call("POST", "/search", "", 429)
	call("POST", "/search", "", 200)
	call("POST", "/mock/mode?mode=500", "", 204)
	call("POST", "/search", "", 500)
	call("POST", "/search", "", 500)
	call("POST", "/mock/mode?mode=prohibited", "", 204)
	if b := call("POST", "/search", "", 403).Body.String(); !strings.Contains(b, `"tag":"PROHIBITED_CONTENT"`) {
		t.Errorf("prohibited body = %s", b)
	}
	call("POST", "/mock/mode?mode=empty", "", 204)
	if b := call("POST", "/search", "last", 200).Body.String(); !strings.Contains(b, `"results":[]`) {
		t.Errorf("empty body = %s", b)
	}
	const page = `{"urls":["https://example.com/a?b=1&c=2"]}`
	if b := call("POST", "/contents", page, 200).Body.String(); !strings.Contains(b, `"text":""`) {
		t.Errorf("empty page = %s", b)
	}
	call("POST", "/mock/mode?mode=unavailable", "", 204)
	if b := call("POST", "/contents", page, 200).Body.String(); !strings.Contains(b, `"results":[]`) || !strings.Contains(b, "CRAWL_NOT_FOUND") {
		t.Errorf("unavailable page = %s", b)
	}
	for mode, status := range map[string]int{"429": 429, "500": 500, "prohibited": 403, "ok": 200} {
		call("POST", "/mock/mode?mode="+mode, "", 204)
		if b := call("POST", "/contents", page, status).Body.String(); mode == "ok" && !strings.Contains(b, "Text of the mock page.") {
			t.Errorf("page = %s", b)
		}
	}
	call("POST", "/mock/mode?mode=other", "", 400)
	call("POST", "/mock/mode?mode=429&times=0", "", 400)
	if b := call("GET", "/mock/requests", "", 200).Body.String(); !strings.Contains(b, `"body":"first"`) || !strings.Contains(b, `"body":"last"`) {
		t.Errorf("requests = %s", b)
	}
	call("POST", "/mock/reset", "", http.StatusNoContent)
	if b := call("GET", "/mock/requests", "", 200).Body.String(); b != "[]\n" {
		t.Errorf("requests after reset = %q", b)
	}
	call("POST", "/search", "", 200)
}
