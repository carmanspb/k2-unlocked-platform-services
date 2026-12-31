package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestAutomaticPackageHandoffPreservesLegacyMeaning(t *testing.T) {
	for _, tc := range []struct {
		name string
		data []byte
		err  error
		want string
	}{
		{"enabled", []byte("on\n"), nil, "on\n"},
		{"legacy_disabled_or_missing", nil, os.ErrNotExist, "off\n"},
		{"unexpected_marker", []byte("off\n"), nil, ""},
		{"unreadable", nil, errors.New("invalid owner"), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := handoffAutomaticPackages(tc.data, tc.err)
			if (err != nil) != (tc.want == "") || string(got) != tc.want {
				t.Fatalf("%q %v", got, err)
			}
		})
	}
}

func TestAutomaticPackageUpgradeDoesNotAdoptNewDefault(t *testing.T) {
	p := platform{etc: t.TempDir()}
	dir, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	if err = os.MkdirAll(filepath.Dir(p.autoFile()), 0755); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"off\n", "on\n"} {
		if want == "on\n" && os.Geteuid() != 0 {
			continue
		}
		if err = os.WriteFile(p.autoFile(), []byte("on\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if want == "on\n" {
			if err = dir.WriteFile("automatic-packages", []byte("on\n"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		if err = p.restoreAutomaticPackages(dir); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(p.autoFile())
		if err != nil || string(b) != want || p.automaticPackages() != (want == "on\n") {
			t.Fatal(string(b), err)
		}
	}
}
