package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"
)

func fetchBody(link string) string {
	b, _ := json.Marshal(map[string]any{"url": link})
	return string(b)
}

type page struct {
	URL, Title, Text string
	Error            string `json:"fetch_error"` // page_unavailable; left out on success
	Truncated        bool
}

func (t *suite) fetch(link string) (page, int, error) {
	var p page
	_, _, res, err := t.call("web-fetch", fetchBody(link), t.clientHeaders())
	if err != nil {
		return p, 0, err
	}
	err = json.Unmarshal(res.opened["output"], &p)
	return p, res.units, err
}

func (t *suite) webFetch() {
	const tool = "web-fetch"
	link := "https://example.com/" + t.kept + "?page=2"
	t.protocol(tool, fetchBody(link))

	t.test("web-fetch: a page, 1 unit, the link unchanged", func() error {
		p, units, err := t.fetch(link)
		if err != nil {
			return err
		}
		if units != 1 || p.URL != link || p.Text == "" || p.Error != "" {
			return fmt.Errorf("units=%d, link kept %t, text %d bytes, error %q", units, p.URL == link, len(p.Text), p.Error)
		}
		got, err := t.c.recorded(t.ctx)
		if err != nil || len(got) != 1 || !strings.Contains(got[0].Body, link) {
			return fmt.Errorf("mockexa got %d requests, or another link, %v", len(got), err)
		}
		return t.ownHeaders(got[0])
	})
	t.test("web-fetch: max_chars cuts the text", func() error {
		b, _ := json.Marshal(map[string]any{"url": link, "max_chars": 5})
		_, _, res, err := t.call(tool, string(b), nil)
		if err != nil {
			return err
		}
		var p page
		if json.Unmarshal(res.opened["output"], &p) != nil || res.units != 1 || !p.Truncated || p.Text == "" || utf8.RuneCountInString(p.Text) > 5 {
			return fmt.Errorf("units=%d, text %d bytes, truncated %t", res.units, len(p.Text), p.Truncated)
		}
		return nil
	})
	t.fails("web-fetch: max_chars 0: 400", "ok", tool, `{"url":"https://example.com/","max_chars":0}`, 400, "invalid_tool_input", 0)
	t.fails("web-fetch: Exa does not answer: 502", "timeout", tool, fetchBody(link), 502, "tool_backend_failed", 1)
	for mode, what := range map[string]string{"unavailable": "cannot be opened", "empty": "has no text"} {
		t.test("web-fetch: a page that "+what+": 200, 0 units", func() error {
			if err := t.c.mock(t.ctx, "/mock/mode?mode="+mode); err != nil {
				return err
			}
			p, units, err := t.fetch(link)
			if err == nil && (units != 0 || p.Text != "" || p.Error != "page_unavailable") {
				err = fmt.Errorf("units=%d, text %d bytes, error %q", units, len(p.Text), p.Error)
			}
			return err
		})
	}
	for what, bad := range map[string]string{
		"with a password":         "https://user:" + t.personal + "@example.com/",
		"with a token":            "https://example.com/?token=" + t.personal,
		"to a private address":    "http://192.168.77.13/" + t.personal,
		"to a name in the stack":  "http://broker:3080/" + t.personal,
		"to the metadata address": "http://169.254.169.254/" + t.personal,
		"with another scheme":     "file:///etc/" + t.personal,
	} {
		t.fails("web-fetch: a link "+what+": 400, not sent", "ok", tool, fetchBody(bad), 400, "invalid_tool_input", 0)
	}
	t.fails("web-fetch: Exa answers 500: 502", "500", tool, fetchBody(link), 502, "tool_backend_failed", 1)
	t.fails("web-fetch: Exa keeps answering 429: 502 after 1 + 2 retries", "429", tool, fetchBody(link), 502, "tool_backend_failed", 3)
	t.fails("web-fetch: Exa refuses the content: 400", "prohibited", tool, fetchBody(link), 400, "invalid_tool_input", 1)
}
