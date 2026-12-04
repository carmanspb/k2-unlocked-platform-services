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
	plan, err := loadLayout("layout.json", []string{"klipper"})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := repair(root, mount, os.Geteuid(), os.Getegid(), plan); err != nil {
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

func TestCustomLayout(t *testing.T) {
	plan, err := parseLayout([]byte(`{
		"directories": [
			{"path":".k2-unlocked/extras","mode":"2770","application":"custom"},
			{"path":".k2-unlocked","mode":"0755"}
		],
		"shared_directories":["recordings/finished","recordings"],
		"links":[{"path":".k2-unlocked/media","target":"recordings/finished"}]
	}`), []string{"custom"})
	if err != nil {
		t.Fatal(err)
	}
	mount := t.TempDir()
	root, err := os.OpenRoot(mount)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := repair(root, mount, os.Geteuid(), os.Getegid(), plan); err != nil {
		t.Fatal(err)
	}
	info, err := root.Stat(".k2-unlocked/extras")
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode() & (os.ModePerm | os.ModeSetgid); got != os.ModeSetgid|0770 {
		t.Fatalf("directory mode = %v", got)
	}
	got, err := root.Readlink(".k2-unlocked/media")
	if err != nil || got != filepath.Join(mount, "recordings/finished") {
		t.Fatalf("media link = %q, %v", got, err)
	}
	if err := plan.verifyWebLayout(); err == nil {
		t.Fatal("accepted web selection without a declared state directory")
	}
}

func TestRejectInvalidLayouts(t *testing.T) {
	const root = `{"path":".k2-unlocked","mode":"0755"}`
	for name, raw := range map[string]string{
		"escaping directory":     `{"directories":[` + root + `,{"path":".k2-unlocked/../elsewhere","mode":"0755"}]}`,
		"missing parent":         `{"directories":[` + root + `,{"path":".k2-unlocked/missing/child","mode":"0755"}]}`,
		"duplicate entry":        `{"directories":[` + root + `,` + root + `]}`,
		"unsupported mode":       `{"directories":[` + root + `,{"path":".k2-unlocked/setuid","mode":"4755"}]}`,
		"undeclared link target": `{"directories":[` + root + `],"links":[{"path":".k2-unlocked/media","target":"recordings"}]}`,
		"absolute shared path":   `{"directories":[` + root + `],"shared_directories":["/etc"]}`,
		"unknown field":          `{"directories":[` + root + `],"execute":"ignored"}`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := parseLayout([]byte(raw), nil); err == nil {
				t.Fatal("accepted invalid layout")
			}
		})
	}
}
