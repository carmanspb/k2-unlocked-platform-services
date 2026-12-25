package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFeatureSwitchesSurviveRestart(t *testing.T) {
	original, err := os.ReadFile("config.cfg")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "print-watch.cfg")
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	c, err := readConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	model := filepath.Join(t.TempDir(), "failed-print")
	for _, ext := range []string{".param", ".bin"} {
		if err := os.WriteFile(model+ext, []byte("test"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	c.PrintModelPath = model
	s := newService(c)
	s.configPath = path
	if err := s.setEnabled(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	if err := s.setPrintEnabled(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	restarted, err := readConfig(path)
	if err != nil || !restarted.Enabled || !restarted.PrintEnabled || restarted.Threshold != c.Threshold {
		t.Fatalf("restarted config = %+v, %v", restarted, err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "camera_nv12_url=") {
		t.Fatal("unrelated config content changed")
	}
	if err := s.setEnabled(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if err := s.setPrintEnabled(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	restarted, err = readConfig(path)
	if err != nil || restarted.Enabled || restarted.PrintEnabled {
		t.Fatalf("disabled config = %+v, %v", restarted, err)
	}
}

func TestSwitchSaveFailureKeepsRuntimeState(t *testing.T) {
	s := newService(config{})
	s.configPath = filepath.Join(t.TempDir(), "missing.cfg")
	if err := s.setEnabled(context.Background(), true); err == nil || s.enabled {
		t.Fatalf("bed switch = %t, %v", s.enabled, err)
	}
}
