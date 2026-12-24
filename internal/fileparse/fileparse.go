// Package fileparse is the file-parse tool: it turns a PDF or a text file into
// text, and its scanned pages into pictures for a caller that can read them. PDFs
// are untrusted and go to file-parser, a separate container without
// a network, over a Unix socket; text is handled here.
package fileparse

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/0gfoundation/0g-tool-server/internal/tool"
)

const (
	maxFile          = 7 << 20
	maxFilenameChars = 255
	// maxInput leaves room for the file in base64, which adds a third, for the
	// name, and for the request around the input.
	maxInput = 10 << 20

	// maxText is the most text returned, in bytes.
	maxText = 200_000
	// maxPages is how many pages file-parser reads, and the most units.
	maxPages = 200
	// maxScans is the most pages returned as pictures.
	maxScans = 10
	// maxImage and maxImages bound the pictures, one and all together, in bytes.
	maxImage  = 1 << 20
	maxImages = 7 << 19

	// maxDuration covers 5 seconds of waiting for a turn, here or in
	// file-parser, 30 of parsing there, and 2 for the transfer.
	maxWait     = 5 * time.Second
	maxDuration = maxWait + 32*time.Second
	// maxReply is far above what file-parser sends: 3.5 MiB of pictures in
	// base64, and 512 KiB of text that JSON can make six times as long.
	maxReply = 16 << 20
)

// Tool is the file-parse tool.
type Tool struct{ client *http.Client }

// maxSocketPath is what fits into a Unix socket address on every system.
const maxSocketPath = 103

// New returns the tool on top of the file-parser that listens on socket. It
// need not be running: each file connects anew.
func New(socket string) (*Tool, error) {
	if !filepath.IsAbs(socket) || len(socket) > maxSocketPath {
		return nil, fmt.Errorf("not an absolute path of at most %d bytes", maxSocketPath)
	}
	return &Tool{&http.Client{
		Timeout: maxDuration,
		Transport: &http.Transport{ // no proxy
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return new(net.Dialer).DialContext(ctx, "unix", socket)
			},
			DisableKeepAlives: true, // so that a restart of file-parser leaves no dead connections
		},
		// A file goes nowhere else.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

// Name implements tool.Tool.
func (*Tool) Name() string { return "file-parse" }

// MaxInput implements tool.Tool.
func (*Tool) MaxInput() int { return maxInput }

// MaxDuration implements tool.Tool.
func (*Tool) MaxDuration() time.Duration { return maxDuration }

type output struct {
	Text      string `json:"text"`
	Pages     int    `json:"pages"`
	Truncated bool   `json:"truncated"`
}

// Run implements tool.Tool.
func (t *Tool) Run(ctx context.Context, input json.RawMessage) (tool.Result, error) {
	file, scans, ok := decode(input)
	switch {
	case !ok:
		return tool.Result{}, tool.InvalidInput("")
	// The content decides, not the name.
	case bytes.HasPrefix(file, []byte("%PDF")):
		parsed, err := t.parsePDF(ctx, file, scans)
		if err != nil {
			return tool.Result{}, err
		}
		if scans >= 0 && parsed.Checked != nil { // nil: an older file-parser
			return inParts(parsed, scans)
		}
		out, units := fromPDF(parsed.parsed)
		return tool.Result{Output: out, Units: units}, nil
	case utf8.Valid(file) && bytes.IndexByte(file, 0) < 0:
		text := cut(string(file))
		return tool.Result{Output: output{Text: text, Pages: 1, Truncated: len(text) < len(file)}, Units: 1}, nil
	}
	return tool.Result{}, &tool.Error{
		Status:  http.StatusBadRequest,
		Message: "Only PDF and UTF-8 text files are supported.",
		Type:    "invalid_request_error",
		Code:    "unsupported_file_type",
	}
}

// decode returns the file, and how many pages the caller can read as pictures:
// below 0 if it does not say. The name is only checked.
func decode(raw json.RawMessage) (file []byte, scans int, ok bool) {
	var input struct {
		Filename string `json:"filename"`
		FileData string `json:"file_data"`
		OCRPages *int   `json:"ocr_pages"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &input) != nil {
		return nil, 0, false
	}
	scans = -1
	if input.OCRPages != nil {
		if scans = *input.OCRPages; scans < 0 || scans > maxScans {
			return nil, 0, false
		}
	}
	if n := utf8.RuneCountInString(input.Filename); n < 1 || n > maxFilenameChars {
		return nil, 0, false
	}
	file, err := base64.StdEncoding.DecodeString(input.FileData)
	return file, scans, err == nil && len(file) >= 1 && len(file) <= maxFile
}

// parsed is file-parser's answer.
type parsed struct {
	Text  string `json:"text"` // every page ends with a form feed
	Pages int    `json:"pages"`
	Cut   bool   `json:"cut"`
}

// parsedScans is file-parser's answer to a caller that reads pictures.
type parsedScans struct {
	parsed
	// Checked is how many pages file-parser looked at. It is not set by older
	// versions, which know nothing of scans. What it did not look at must not be
	// taken for text.
	Checked *int   `json:"checked"`
	Scans   []scan `json:"scans"` // ordered by page
}

// scan is a page whose text has to be read from its picture.
type scan struct {
	Page    int    `json:"page"`
	JPEG    []byte `json:"jpeg"`
	Missing string `json:"missing"` // why there is no picture
	Garbled bool   `json:"garbled"` // the text of the page has no meaning
}

func (t *Tool) parsePDF(ctx context.Context, file []byte, scans int) (parsedScans, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://file-parser/parse", bytes.NewReader(file))
	if err != nil {
		return parsedScans{}, tool.BackendFailed("file-parser: bad request")
	}
	req.Header.Set("Max-Wait-Ms", strconv.FormatInt(waitLeft(ctx).Milliseconds(), 10))
	if scans >= 0 {
		req.Header.Set("Max-Scans", strconv.Itoa(scans))
	}
	resp, err := t.client.Do(req)
	if err != nil {
		return parsedScans{}, tool.BackendFailed("file-parser: " + failure(err))
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxReply))
	if err != nil {
		return parsedScans{}, tool.BackendFailed("file-parser: " + failure(err))
	}

	switch resp.StatusCode {
	case http.StatusOK:
		var p parsedScans
		if json.Unmarshal(body, &p) != nil || p.Pages < 1 {
			return parsedScans{}, tool.BackendFailed("file-parser: malformed answer")
		}
		return p, nil
	case http.StatusUnprocessableEntity:
		return parsedScans{}, unparsable(body)
	case http.StatusServiceUnavailable:
		return parsedScans{}, tool.Busy("file-parser: busy")
	}
	return parsedScans{}, tool.BackendFailed(fmt.Sprintf("file-parser: status %d", resp.StatusCode))
}

// waitLeft is how long the file may still wait for its turn, so that the time
// for parsing it is left before ctx ends.
func waitLeft(ctx context.Context) time.Duration {
	deadline, ok := ctx.Deadline()
	if !ok {
		return maxWait
	}
	return min(max(time.Until(deadline)-(maxDuration-maxWait), 0), maxWait)
}

// failure describes a transport error without its text, which may quote the answer.
func failure(err error) string {
	var timeout interface{ Timeout() bool }
	switch {
	case errors.Is(err, context.Canceled):
		return "caller left"
	case errors.As(err, &timeout) && timeout.Timeout():
		return "no answer in time"
	}
	return "unreachable"
}

// unparsable is the error for a file that file-parser refused.
func unparsable(body []byte) *tool.Error {
	var answer struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(body, &answer) // the reason is then unknown
	reason := "unknown"
	switch answer.Error {
	case "unreadable", "crashed", "no_text", "timeout":
		reason = answer.Error
	}
	return &tool.Error{
		Status:  http.StatusBadRequest,
		Message: "The file could not be parsed. It may be damaged, encrypted, a scan without text, or too complex.",
		Type:    "invalid_request_error",
		Code:    "file_parse_failed",
		Reason:  "file-parser: " + reason,
	}
}

// fromPDF returns the output and the number of pages to charge: those from the
// first to the last with text in the output, blank ones in between included.
func fromPDF(p parsed) (output, int) {
	text := p.Text
	// Drop the blank pages at the start, but not the indent of the first line.
	blank := len(text) - len(strings.TrimLeftFunc(text, unicode.IsSpace))
	text = text[strings.LastIndexByte(text[:blank], '\f')+1:]
	text = strings.TrimRightFunc(text, unicode.IsSpace)

	shown := strings.TrimRightFunc(cut(text), unicode.IsSpace)
	units := 0
	if shown != "" {
		units = min(strings.Count(shown, "\f")+1, p.Pages, maxPages)
	}
	return output{
		Text:      strings.ReplaceAll(shown, "\f", "\n"),
		Pages:     p.Pages,
		Truncated: p.Cut || p.Pages > maxPages || len(shown) < len(text),
	}, units
}

// cut shortens s to maxText bytes without splitting a character.
func cut(s string) string { return cutTo(s, maxText) }

func cutTo(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
