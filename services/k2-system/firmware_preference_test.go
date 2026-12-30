package main

import (
	"os"
	"path/filepath"
	"testing"
)

func fixtureFirmwarePreference(t *testing.T) func() (*os.Root, error) {
	t.Helper()
	base := t.TempDir()
	if err := os.MkdirAll(filepath.Join(base, firmwareChannelDir), 0700); err != nil {
		t.Fatal(err)
	}
	return func() (*os.Root, error) { return os.OpenRoot(base) }
}
