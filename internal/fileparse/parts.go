package fileparse

import (
	"strings"
	"unicode"

	"github.com/0gfoundation/0g-tool-server/internal/tool"
)

// partsOutput is the output for a caller that reads scanned pages itself. It
// has no "text", so that the two kinds cannot be mixed up.
type partsOutput struct {
	Pages     int    `json:"pages"`
	Truncated bool   `json:"truncated"`
	Parts     []part `json:"parts"` // ordered by page; blank pages are left out
}

// part is a page with text, with a picture to read, or with neither.
type part struct {
	Page  int    `json:"page"`
	Text  string `json:"text,omitempty"`
	Image []byte `json:"image,omitempty"` // a JPEG
	// Missing says why a page that has to be read from a picture has none:
	// "limit", "too_large" or "failed".
	Missing string `json:"missing,omitempty"`
}

// inParts returns the pages one by one. Only those whose text is returned as
// the content of the page are charged for: the caller pays for reading the
// others.
func inParts(p parsedScans, limit int) (tool.Result, error) {
	malformed := tool.BackendFailed("file-parser: malformed answer")
	pages := strings.Split(strings.TrimSuffix(p.Text, "\f"), "\f")
	checked := *p.Checked
	if p.Text == "" {
		pages = nil
	}
	if checked < 0 || checked > len(pages) || len(pages) > p.Pages {
		return tool.Result{}, malformed
	}
	scans, images, size, last := make(map[int]scan, len(p.Scans)), 0, 0, 0
	for _, s := range p.Scans {
		switch s.Missing {
		case "":
			images++
			size += len(s.JPEG)
		case "limit", "too_large", "failed":
		default:
			return tool.Result{}, malformed
		}
		if s.Page <= last || s.Page > checked || (len(s.JPEG) == 0) == (s.Missing == "") || len(s.JPEG) > maxImage {
			return tool.Result{}, malformed
		}
		scans[s.Page], last = s, s.Page
	}
	if images > limit || size > maxImages {
		return tool.Result{}, malformed
	}

	out := partsOutput{Pages: p.Pages, Truncated: p.Cut || p.Pages > maxPages || checked < len(pages), Parts: []part{}}
	units, room := 0, maxText
	for i, text := range pages[:min(checked, maxPages)] {
		text = strings.TrimRightFunc(text, unicode.IsSpace)
		s, isScan := scans[i+1]
		if text == "" && !isScan {
			continue
		}
		if room == 0 {
			out.Truncated = true
			break
		}
		shown := strings.TrimRightFunc(cutTo(text, room), unicode.IsSpace)
		// Text without a meaning takes room as well: file-parser counts in the
		// same way to find out which pages it has to look at.
		if len(shown) < len(text) {
			out.Truncated, room = true, 0
		} else {
			room -= len(shown)
		}
		if s.Garbled {
			shown = ""
		}
		if shown == "" && !isScan {
			break // nothing to see fits
		}
		if !isScan {
			units++
		}
		out.Parts = append(out.Parts, part{i + 1, shown, s.JPEG, s.Missing})
	}
	return tool.Result{Output: out, Units: units}, nil
}
