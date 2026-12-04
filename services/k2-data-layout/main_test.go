package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRepairPreservesData(t *testing.T) {
	mount := t.TempDir()
	root, err := os.OpenRoot(mount)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.MkdirAll(managedRoot+"/printer_data/config/printer", 0755); err != nil {
		t.Fatal(err)
	}
	cfg := managedRoot + "/printer_data/config/printer/printer.cfg"
	conflict := managedRoot + "/printer_data/logs"
	for path, content := range map[string]string{cfg: "calibrated", conflict: "old logs"} {
		if err := root.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := repair(root, mount, os.Geteuid(), os.Getegid(), []string{"klipper"}); err != nil {
			t.Fatal(err)
		}
	}
	content, err := root.ReadFile(cfg)
	if err != nil || string(content) != "calibrated" {
		t.Fatalf("live settings = %q, %v", content, err)
	}
	backups, err := filepath.Glob(filepath.Join(mount, conflict+".k2-preserved-*"))
	if err != nil || len(backups) != 1 {
		t.Fatalf("preserved paths = %v, %v", backups, err)
	}
	content, err = os.ReadFile(backups[0])
	if err != nil || string(content) != "old logs" {
		t.Fatalf("preserved file = %q, %v", content, err)
	}
	if _, err := root.Lstat(managedRoot + "/printer_data/config/printer/camera"); !os.IsNotExist(err) {
		t.Fatalf("created directory for unselected camera: %v", err)
	}
	link, err := root.Readlink(managedRoot + "/printer_data/gcodes")
	if err != nil || link != filepath.Join(mount, "printer_data/gcodes") {
		t.Fatalf("G-code target = %q, %v", link, err)
	}
}
