// Package pdftext reads the text of PDF files with poppler's pdftotext, and
// draws the pages that have none with pdftoppm. The files are untrusted: every
// run is limited in time, memory and output.
//
// Nothing that poppler prints about a file is kept: it can quote the file.
package pdftext

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	// MaxPages is how many pages of a file are read.
	MaxPages = 200
	// maxText is how much text is kept of a file, in bytes. A small file can
	// expand to gigabytes. The caller returns less than half of this (MaxShown).
	maxText = 512 << 10
	// maxMemory is the address space of one poppler process, in KiB. Without it
	// a file could exhaust the container and take the others down with it.
	// README.md derives the container's limit from it. Emulating amd64 on a Mac
	// takes some 290 MiB of it.
	maxMemory = 512 << 10
)

// Failures caused by the file. Any other error is not the file's fault.
var (
	ErrUnreadable = errors.New("unreadable") // damaged, or needs a password
	ErrCrashed    = errors.New("crashed")    // such as when it takes too much memory
	ErrNoText     = errors.New("no_text")    // such as a scan
	ErrTimeout    = errors.New("timeout")
)

// ErrBusy means that no slot became free in time.
var ErrBusy = errors.New("busy")

// Result is the text of a file.
type Result struct {
	// Text ends every page with a form feed, except where it was cut. It holds
	// no others.
	Text string
	// Pages is the number of pages that the file claims, read or not.
	Pages int
	// Cut is set if the text was longer than what is kept, or if some of the
	// first MaxPages pages are missing in the file.
	Cut bool
}

// Parser limits how many files are read at a time.
type Parser struct {
	slots chan struct{}
	limit time.Duration
}

// New returns a Parser that reads up to slots files at a time, each for at most
// limit. New fails if poppler does not run.
func New(slots int, limit time.Duration) (*Parser, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, name := range []string{"pdftotext", "pdfinfo", "pdftoppm", "pdfimages"} {
		if err := run(ctx, io.Discard, name, "-v"); err != nil {
			return nil, fmt.Errorf("%s does not run: %w", name, err)
		}
	}
	return &Parser{make(chan struct{}, slots), limit}, nil
}

// Parse reads the file that open returns, after waiting for its turn for at most
// wait. It calls open only when it is the file's turn, so that waiting files
// take no memory, and passes the time by which the file must have been read.
func (p *Parser) Parse(ctx context.Context, wait time.Duration, open func(deadline time.Time) io.Reader) (Result, error) {
	res, _, err := p.ParseScans(ctx, wait, -1, open)
	return res, err
}

// ParseScans is Parse for a caller that can read pictures: it also returns the
// pages without readable text, up to limit of them drawn. A file that has only
// such pages is then no failure. With a limit below 0 it is the same as Parse.
func (p *Parser) ParseScans(ctx context.Context, wait time.Duration, limit int, open func(deadline time.Time) io.Reader) (Result, Scans, error) {
	if err := p.acquire(ctx, wait); err != nil {
		return Result{}, Scans{}, err
	}
	defer func() { <-p.slots }()

	deadline := time.Now().Add(p.limit)
	path, err := save(open(deadline))
	if err != nil {
		return Result{}, Scans{}, err
	}
	defer os.Remove(path)

	limited, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	res, pics, err := read(limited, path, limit)
	if err != nil && limited.Err() != nil {
		// Whatever the error says, the process was killed.
		if ctx.Err() != nil {
			return Result{}, Scans{}, ctx.Err() // the caller has left
		}
		return Result{}, Scans{}, ErrTimeout
	}
	return res, pics, err
}

// acquire takes a slot. A free one is taken even if wait is 0.
func (p *Parser) acquire(ctx context.Context, wait time.Duration) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	select {
	case p.slots <- struct{}{}:
		return nil
	default:
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case p.slots <- struct{}{}:
		return nil
	case <-timer.C:
		return ErrBusy
	case <-ctx.Done():
		return ctx.Err()
	}
}

// save writes the file to the temporary directory, which must be in memory.
func save(r io.Reader) (path string, err error) {
	f, err := os.CreateTemp("", "file-")
	if err != nil {
		return "", err
	}
	_, err = io.Copy(f, r)
	if err = errors.Join(err, f.Close()); err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

func read(ctx context.Context, path string, limit int) (Result, Scans, error) {
	broken, cut, err := text(ctx, path)
	if err != nil {
		return Result{}, Scans{}, err
	}
	empty := strings.TrimSpace(broken) == ""
	if empty && limit < 0 {
		return Result{}, Scans{}, ErrNoText
	}
	plain, _, err := text(ctx, path, "-nopgbrk")
	if err != nil {
		return Result{}, Scans{}, err
	}
	info := &pageLines{}
	if err := run(ctx, info, "pdfinfo", path); err != nil {
		return Result{}, Scans{}, err
	}
	pages, err := pageCount(info.lines)
	if err != nil {
		return Result{}, Scans{}, err
	}

	res := Result{Pages: pages, Cut: cut}
	var read int
	res.Text, read = markPages(broken, plain)
	if read > pages {
		// It would be charged for too few. No file is known that gets here.
		return Result{}, Scans{}, ErrUnreadable
	}
	if read < min(pages, MaxPages) {
		res.Cut = true // poppler skips a page that it cannot find
	}
	pics := Scans{Checked: read, List: []Scan{}}
	// If a page was skipped, the others have moved up, and it is not known
	// which page a text belongs to. That cannot be told from pages that are
	// missing because the text was cut; those are far behind what is returned.
	if limit >= 0 && (cut || !res.Cut) {
		pics = scans(ctx, path, res.Text, limit)
	}
	if limit >= 0 && nothing(res.Text, pics) {
		return Result{}, Scans{}, ErrNoText
	}
	return res, pics, nil
}

// nothing reports whether the pages that were looked at have neither text with a
// meaning, nor a scan that can be read, now or by asking for more of them.
func nothing(text string, scans Scans) bool {
	pages := strings.Split(text, "\f")
	pages = pages[:min(scans.Checked, len(pages))]
	for _, s := range scans.List {
		if s.Missing == "" || s.Missing == OverLimit {
			return false
		}
		if s.Garbled {
			pages[s.Page-1] = ""
		}
	}
	return strings.TrimSpace(strings.Join(pages, "")) == ""
}

// text returns the start of the file's text, and whether there is more.
func text(ctx context.Context, path string, options ...string) (string, bool, error) {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	out := &head{limit: maxText, full: stop}
	args := append([]string{"-q", "-layout", "-enc", "UTF-8", "-l", strconv.Itoa(MaxPages)}, options...)
	if err := run(ctx, out, "pdftotext", append(args, path, "-")...); err != nil && !out.cut {
		return "", false, err
	}
	return out.buf.String(), out.cut, nil
}

// markPages returns the text with form feeds only at the ends of pages, and
// their number. The pages are charged for, and the text of a file can hold form
// feeds of its own. So it takes the output of pdftotext with page breaks and
// without: a form feed that is only in the first ends a page. The others become
// spaces.
func markPages(broken, plain string) (string, int) {
	text, pages := []byte(broken), 0
	for i, j := 0, 0; i < len(text); i++ {
		switch {
		case j < len(plain) && text[i] == plain[j]:
			if text[i] == '\f' {
				text[i] = ' '
			}
			j++
		case text[i] == '\f':
			pages++
		}
	}
	return string(text), pages
}

// pageCount reads the "Pages:" line of pdfinfo's output. Lines before and after
// it quote the file, line breaks included, and can imitate it. The pages are
// charged for, so a file with two such lines is refused.
func pageCount(lines []string) (int, error) {
	const label = "Pages:"
	count := ""
	for _, line := range lines {
		if n, ok := strings.CutPrefix(line, label); ok {
			if count != "" {
				return 0, ErrUnreadable
			}
			count = label + n
		}
	}
	n, err := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(count, label)))
	if err != nil {
		return 0, errors.New("pdfinfo printed no page count")
	}
	return n, nil
}

// notRun is the exit status of the shell below if it cannot set the limit. 126
// and 127 are its own, for a program that it cannot start.
const notRun = 125

// run runs a poppler program until it ends or ctx does. It returns
// ErrUnreadable if the program itself fails, and ErrCrashed if a signal ends it.
func run(ctx context.Context, stdout io.Writer, name string, args ...string) error {
	// Go cannot set limits for a child. The shell replaces itself with the
	// program, so there is one process to kill.
	script := fmt.Sprintf(`ulimit -v %d || exit %d; exec "$0" "$@"`, maxMemory, notRun)
	cmd := exec.CommandContext(ctx, "/bin/sh", append([]string{"-c", script, name}, args...)...)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
	cmd.Stdout = stdout // and no Stderr: see the package comment
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second

	err := cmd.Run()
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		return err
	}
	switch code := exit.ExitCode(); {
	case code >= notRun && code <= 127:
		return fmt.Errorf("cannot run %s: exit status %d", name, code)
	case code < 0 || code == 128+int(syscall.SIGABRT): // the latter when emulated
		return ErrCrashed
	}
	return ErrUnreadable
}

// head keeps the first limit bytes and calls full when there are more.
type head struct {
	buf   bytes.Buffer
	limit int
	cut   bool
	full  func()
}

func (h *head) Write(p []byte) (int, error) {
	if room := h.limit - h.buf.Len(); len(p) > room {
		h.buf.Write(p[:room])
		h.cut = true
		h.full()
	} else {
		h.buf.Write(p)
	}
	return len(p), nil
}

// pageLines keeps the lines of pdfinfo's output that begin with "Page", which is
// at most two for each page and one for all, unless the file imitates them.
type pageLines struct {
	lines []string
	line  []byte // the start of the current one
}

func (l *pageLines) Write(p []byte) (int, error) {
	const longest, most = 100, 3 * MaxPages
	for rest := p; len(rest) > 0; {
		part, after, ended := bytes.Cut(rest, []byte("\n"))
		l.line = append(l.line, part[:min(len(part), longest-len(l.line))]...)
		if ended {
			// "Pages:" is always kept, so that a second one is noticed.
			if bytes.HasPrefix(l.line, []byte("Pages:")) && len(l.lines) < 2*most ||
				bytes.HasPrefix(l.line, []byte("Page ")) && len(l.lines) < most {
				l.lines = append(l.lines, string(l.line))
			}
			l.line = l.line[:0]
		}
		rest = after
	}
	return len(p), nil
}
