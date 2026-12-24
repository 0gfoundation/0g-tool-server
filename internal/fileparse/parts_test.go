package fileparse

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

func inputOCR(file []byte, pages string) json.RawMessage {
	return json.RawMessage(`{"filename":"x.pdf","file_data":"` + base64.StdEncoding.EncodeToString(file) + `","ocr_pages":` + pages + `}`)
}

func TestParts(t *testing.T) {
	big := strings.Repeat("x", maxText-1)
	for _, c := range []struct {
		name, from, want string
		units            int
	}{
		{"mixed", `{"text":"a\n\f\f\f12\n\f","pages":4,"checked":4,"scans":[{"page":2,"jpeg":"QUJD"},{"page":4,"missing":"limit"}]}`,
			`{"pages":4,"truncated":false,"parts":[{"page":1,"text":"a"},{"page":2,"image":"QUJD"},{"page":4,"text":"12","missing":"limit"}]}`, 1},
		{"only scans", `{"text":"\f3\f","pages":2,"checked":2,"scans":[{"page":1,"jpeg":"QUJD"},{"page":2,"jpeg":"QUJD"}]}`,
			`{"pages":2,"truncated":false,"parts":[{"page":1,"image":"QUJD"},{"page":2,"text":"3","image":"QUJD"}]}`, 0},
		{"garbled", `{"text":"@@\f@@\f","pages":2,"checked":2,"scans":[{"page":1,"jpeg":"QUJD","garbled":true},{"page":2,"missing":"failed","garbled":true}]}`,
			`{"pages":2,"truncated":false,"parts":[{"page":1,"image":"QUJD"},{"page":2,"missing":"failed"}]}`, 0},
		{"pages not looked at", `{"text":"a\f\f@\f","pages":3,"checked":1,"scans":[]}`, `{"pages":3,"truncated":true,"parts":[{"page":1,"text":"a"}]}`, 1},
		{"garbled text leaves less room", `{"text":"` + big + `\fbc\f","pages":2,"checked":2,"scans":[{"page":1,"jpeg":"QUJD","garbled":true}]}`,
			`{"pages":2,"truncated":true,"parts":[{"page":1,"image":"QUJD"},{"page":2,"text":"b"}]}`, 1},
		{"garbled text takes room", `{"text":"` + big + `x\fb\f","pages":2,"checked":1,"scans":[{"page":1,"jpeg":"QUJD","garbled":true}]}`,
			`{"pages":2,"truncated":true,"parts":[{"page":1,"image":"QUJD"}]}`, 0},
		{"exactly the limit, then a blank page", `{"text":"` + big + `x\f\f","pages":2,"checked":1,"scans":[]}`,
			`{"pages":2,"truncated":true,"parts":[{"page":1,"text":"` + big + `x"}]}`, 1},
		{"only a cut page", `{"text":"` + big + `xyz","pages":1,"cut":true,"checked":1,"scans":[]}`,
			`{"pages":1,"truncated":true,"parts":[{"page":1,"text":"` + big + `x"}]}`, 1},
		{"nothing but an indent fits", `{"text":"` + big + `\f   b\f","pages":2,"checked":2,"scans":[]}`,
			`{"pages":2,"truncated":true,"parts":[{"page":1,"text":"` + big + `"}]}`, 1},
		{"no room for a scan", `{"text":"` + big + `x\f\f","pages":2,"checked":2,"scans":[{"page":2,"jpeg":"QUJD"}]}`,
			`{"pages":2,"truncated":true,"parts":[{"page":1,"text":"` + big + `x"}]}`, 1},
		{"cut by file-parser", `{"text":"a\f","pages":1,"cut":true,"checked":1,"scans":[]}`, `{"pages":1,"truncated":true,"parts":[{"page":1,"text":"a"}]}`, 1},
		{"no scans", `{"text":" a\f\fb\f","pages":3,"checked":3,"scans":[]}`, `{"pages":3,"truncated":false,"parts":[{"page":1,"text":" a"},{"page":3,"text":"b"}]}`, 2},
		{"more pages than are read", `{"text":"a\f","pages":201,"checked":1,"scans":[]}`, `{"pages":201,"truncated":true,"parts":[{"page":1,"text":"a"}]}`, 1},
		{"text over the limit", `{"text":"` + big + `\fbc\fd\f","pages":3,"checked":3,"scans":[]}`,
			`{"pages":3,"truncated":true,"parts":[{"page":1,"text":"` + big + `"},{"page":2,"text":"b"}]}`, 2},
		{"not one character fits", `{"text":"` + big + `\f搜\f","pages":2,"checked":2,"scans":[]}`,
			`{"pages":2,"truncated":true,"parts":[{"page":1,"text":"` + big + `"}]}`, 1},
	} {
		tl := newTool(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Max-Scans") != "10" {
				t.Errorf("Max-Scans = %q", r.Header.Get("Max-Scans"))
			}
			reply(200, c.from)(w, r)
		})
		res, err := tl.Run(context.Background(), inputOCR([]byte("%PDF"), "10"))
		got, _ := json.Marshal(res.Output)
		if err != nil || string(got) != c.want || res.Units != c.units {
			t.Errorf("%s: units %d, %v, %.300s", c.name, res.Units, err, got)
		}
	}
}

// TestLargestAnswer checks that the most that file-parser can send is read, and
// that what comes of it stays below what the gateway reads once it is sealed.
func TestLargestAnswer(t *testing.T) {
	pic := base64.StdEncoding.EncodeToString(make([]byte, 7<<19/4))
	var scans []string
	for _, page := range []string{"2", "3", "4", "5"} {
		scans = append(scans, `{"page":`+page+`,"jpeg":"`+pic+`"}`)
	}
	text := strings.Repeat(`\u003c`, maxText-1)
	from := `{"text":"` + text + `\f\f\f\f\f` + strings.Repeat(`\u003c`, 512<<10-maxText) + `","pages":6,"checked":5,"scans":[` + strings.Join(scans, ",") + `]}`
	res, err := newTool(t, reply(200, from)).Run(context.Background(), inputOCR([]byte("%PDF"), "10"))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(res.Output)
	if sealed := base64.StdEncoding.EncodedLen(len(b)); sealed < 8_000_000 || sealed > 8<<20-100_000 {
		t.Errorf("%d bytes when sealed", sealed)
	}
}

func TestMalformedScans(t *testing.T) {
	for name, scans := range map[string]string{
		"out of order":      `{"page":2,"jpeg":"QUJD"},{"page":1,"jpeg":"QUJD"}`,
		"twice":             `{"page":1,"jpeg":"QUJD"},{"page":1,"jpeg":"QUJD"}`,
		"page 0":            `{"page":0,"jpeg":"QUJD"}`,
		"page not there":    `{"page":4,"jpeg":"QUJD"}`,
		"neither":           `{"page":1}`,
		"both":              `{"page":1,"jpeg":"QUJD","missing":"limit"}`,
		"unknown reason":    `{"page":1,"missing":"` + marker + `"}`,
		"more than allowed": `{"page":1,"jpeg":"QUJD"},{"page":2,"jpeg":"QUJD"},{"page":3,"jpeg":"QUJD"}`,
	} {
		_, err := newTool(t, reply(200, `{"text":"\f\f\f","pages":3,"checked":3,"scans":[`+scans+`]}`)).Run(context.Background(), inputOCR([]byte("%PDF"), "2"))
		check(t, name, err, 502, "tool_backend_failed", "file-parser: malformed answer")
	}
	mib := base64.StdEncoding.EncodeToString(make([]byte, maxImage))
	for name, scans := range map[string]string{
		"picture too large": `{"page":1,"jpeg":"` + base64.StdEncoding.EncodeToString(make([]byte, maxImage+1)) + `"}`,
		"all too large":     `{"page":1,"jpeg":"` + mib + `"},{"page":2,"jpeg":"` + mib + `"},{"page":3,"jpeg":"` + mib + `"},{"page":4,"jpeg":"` + mib + `"}`,
	} {
		_, err := newTool(t, reply(200, `{"text":"\f\f\f\f","pages":4,"checked":4,"scans":[`+scans+`]}`)).Run(context.Background(), inputOCR([]byte("%PDF"), "10"))
		check(t, name, err, 502, "tool_backend_failed", "file-parser: malformed answer")
	}
	_, err := newTool(t, reply(200, `{"text":"a\fb\f","pages":1,"checked":2,"scans":[]}`)).Run(context.Background(), inputOCR([]byte("%PDF"), "2"))
	check(t, "more pages than the file has", err, 502, "tool_backend_failed", "file-parser: malformed answer")
	for _, checked := range []string{"-1", "4"} {
		_, err := newTool(t, reply(200, `{"text":"\f\f\f","pages":3,"checked":`+checked+`}`)).Run(context.Background(), inputOCR([]byte("%PDF"), "2"))
		check(t, "checked "+checked, err, 502, "tool_backend_failed", "file-parser: malformed answer")
	}
}

func TestOCRPages(t *testing.T) {
	for _, bad := range []string{"-1", "11", "1.5", `"3"`, "true"} {
		_, err := newTool(t, unused(t)).Run(context.Background(), inputOCR([]byte("%PDF"), bad))
		check(t, bad, err, 400, "invalid_tool_input", "")
	}
	// Without it, file-parser is asked as before and the answer is the same.
	null := inputOCR([]byte("%PDF"), "null")
	absent := bytes.Replace(null, []byte(`,"ocr_pages":null`), nil, 1)
	if bytes.Equal(null, absent) {
		t.Fatal("ocr_pages is still there")
	}
	for _, in := range [][]byte{null, absent} {
		tl := newTool(t, func(w http.ResponseWriter, r *http.Request) {
			if _, set := r.Header["Max-Scans"]; set {
				t.Error("scans were asked for")
			}
			io.Copy(io.Discard, r.Body)
			io.WriteString(w, `{"text":"a\f","pages":1}`)
		})
		if res, err := tl.Run(context.Background(), in); err != nil || res.Output != (output{"a", 1, false}) || res.Units != 1 {
			t.Errorf("%s: %+v, %v", in, res, err)
		}
	}
	// 0 asks which pages are scans, without pictures.
	tl := newTool(t, func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Max-Scans"); got != "0" {
			t.Errorf("Max-Scans = %q", got)
		}
		reply(200, `{"text":"\f","pages":1,"checked":1,"scans":[{"page":1,"missing":"limit"}]}`)(w, r)
	})
	res, err := tl.Run(context.Background(), inputOCR([]byte("%PDF"), "0"))
	if got, _ := json.Marshal(res.Output); err != nil || string(got) != `{"pages":1,"truncated":false,"parts":[{"page":1,"missing":"limit"}]}` || res.Units != 0 {
		t.Errorf("0: %s, %v", got, err)
	}
	// An older file-parser does not know of scans.
	res, err = newTool(t, reply(200, `{"text":"a\f\f","pages":2}`)).Run(context.Background(), inputOCR([]byte("%PDF"), "10"))
	if err != nil || res.Output != (output{"a", 2, false}) || res.Units != 1 {
		t.Errorf("older file-parser: %+v, %v", res, err)
	}
	// A text file has no pages to draw.
	if res, err := newTool(t, unused(t)).Run(context.Background(), inputOCR([]byte("a"), "10")); err != nil || res.Output != (output{"a", 1, false}) {
		t.Errorf("text file: %+v, %v", res, err)
	}
}
