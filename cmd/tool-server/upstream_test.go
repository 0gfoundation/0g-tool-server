//go:build !mockexa

package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReadRoots(t *testing.T) {
	dir := t.TempDir()
	if _, err := readRoots(filepath.Join(dir, "missing")); err == nil {
		t.Error("a missing file is accepted")
	}
	for name, content := range map[string]string{"empty": "", "no certificate": "hello"} {
		file := filepath.Join(dir, name)
		if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := readRoots(file); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
