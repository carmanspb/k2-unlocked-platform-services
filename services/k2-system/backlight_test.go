package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBacklightSetReadsAndWritesBoundedValues(t *testing.T) {
	dir := t.TempDir()
	for name, value := range map[string]string{"max_brightness": "5\n", "brightness": "5\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	p := platform{backlight: dir}
	percent := 80
	input := struct {
		Percent *int
		On      *bool
	}{Percent: &percent}
	if _, err := p.backlightSet(context.Background(), input); err != nil {
		t.Fatal(err)
	}
	read := func() string {
		t.Helper()
		value, err := os.ReadFile(filepath.Join(dir, "brightness"))
		if err != nil {
			t.Fatal(err)
		}
		return string(value)
	}
	if got := read(); got != "4\n" {
		t.Fatalf("80%% brightness = %q, want 4", got)
	}
	on := false
	input.Percent, input.On = nil, &on
	if _, err := p.backlightSet(context.Background(), input); err != nil {
		t.Fatal(err)
	}
	if got := read(); got != "0\n" {
		t.Fatalf("off brightness = %q, want 0", got)
	}
	on = true
	if _, err := p.backlightSet(context.Background(), input); err != nil {
		t.Fatal(err)
	}
	if got := read(); got != "4\n" {
		t.Fatalf("restored brightness = %q, want 4", got)
	}
	if err := os.WriteFile(filepath.Join(dir, "max_brightness"), []byte(strings.Repeat("1", 33)), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := p.backlightSet(context.Background(), input); err == nil {
		t.Fatal("accepted an oversized backlight value")
	}
}
