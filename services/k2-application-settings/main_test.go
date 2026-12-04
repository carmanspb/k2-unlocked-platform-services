package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestProvision(t *testing.T) {
	sourcePath := t.TempDir()
	targetPath := t.TempDir()
	defaults, err := os.OpenRoot(sourcePath)
	if err != nil {
		t.Fatal(err)
	}
	defer defaults.Close()
	target, err := os.OpenRoot(targetPath)
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()

	write := func(root *os.Root, name, data string) {
		t.Helper()
		if err := root.WriteFile(name, []byte(data), 0644); err != nil {
			t.Fatal(err)
		}
	}
	write(defaults, "K2Plus.cfg", "plus")
	write(defaults, "K2Pro.cfg", "pro")
	write(target, "edited.cfg", "user calibration")
	entries := []setting{
		{Source: "{model}.cfg", Target: "printer.cfg"},
		{Source: "common.cfg", Target: "edited.cfg"},
	}
	if err := provision(defaults, target, "K2Plus", entries); err == nil {
		t.Fatal("expected a missing default to fail validation")
	}
	if _, err := target.Lstat("printer.cfg"); !os.IsNotExist(err) {
		t.Fatalf("preflight failure wrote a settings file: %v", err)
	}

	write(defaults, "common.cfg", "factory")
	for _, model := range []string{"K2Plus", "K2Pro"} {
		if err := provision(defaults, target, model, entries); err != nil {
			t.Fatal(err)
		}
	}
	for name, want := range map[string]string{"printer.cfg": "plus", "edited.cfg": "user calibration"} {
		got, err := target.ReadFile(name)
		if err != nil || string(got) != want {
			t.Errorf("%s = %q, %v; want %q", name, got, err, want)
		}
	}

	if err := os.Symlink(filepath.Join(sourcePath, "common.cfg"), filepath.Join(targetPath, "linked.cfg")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"linked.cfg", "../escape.cfg"} {
		if err := provision(defaults, target, "K2Plus", []setting{{Source: "common.cfg", Target: name}}); err == nil {
			t.Errorf("accepted unsafe target %q", name)
		}
	}
}
