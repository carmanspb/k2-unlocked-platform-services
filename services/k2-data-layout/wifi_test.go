package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestImportRadioConsumesStagingOnce(t *testing.T) {
	directory := t.TempDir()
	wifi := filepath.Join(directory, wifiDirectory)
	staged := filepath.Join(wifi, stagedRadio)
	if err := os.MkdirAll(staged, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staged, "board-data"), []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	for range 2 {
		if err := importRadio(root); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Lstat(staged); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staging must be consumed, got %v", err)
	}
	data, err := os.ReadFile(filepath.Join(wifi, installedRadio, "board-data"))
	if err != nil || string(data) != "fixture" {
		t.Fatalf("installed data = %q, error = %v", data, err)
	}
	if err := os.Mkdir(staged, 0700); err != nil {
		t.Fatal(err)
	}
	if err := importRadio(root); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(staged); err != nil {
		t.Fatalf("unconsumed staging must be preserved, got %v", err)
	}
}
