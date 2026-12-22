package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// At most 100 requests to the real Exa in all. One search can make up to 3
// (tool-server retries a 429 twice), so each is counted as 3. The count lives on
// the machine and survives runs.
const (
	exaBudget         = 100
	requestsPerSearch = 3
)

// spendBudget reserves one search, or refuses. It is reserved first, so a search
// that fails still counts in full.
func spendBudget() error {
	path := filepath.Join(reportsDir, "exa-requests")
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o644)
	isNew := err == nil
	if os.IsExist(err) {
		f, err = os.OpenFile(path, os.O_RDWR, 0)
	}
	if err != nil {
		return err
	}
	defer f.Close() // also releases the lock
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	b, err := io.ReadAll(f)
	if err != nil {
		return err
	}
	used := 0
	if !isNew { // an old file that is empty has lost its count
		if used, err = strconv.Atoi(strings.TrimSpace(string(b))); err != nil || used < 0 {
			return fmt.Errorf("%s does not hold a count", path)
		}
	}
	after := used + requestsPerSearch
	if after > exaBudget {
		return fmt.Errorf("real Exa budget: %d of %d used, a search can add %d", used, exaBudget, requestsPerSearch)
	}
	fmt.Printf("real Exa budget: at most %d of %d used after this search\n", after, exaBudget)
	// The count only grows, so this always covers the old one.
	if _, err := f.WriteAt([]byte(strconv.Itoa(after)+"\n"), 0); err != nil {
		return err
	}
	return f.Sync()
}
