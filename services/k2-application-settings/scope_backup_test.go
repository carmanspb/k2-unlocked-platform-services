package main

import (
	"io/fs"
	"path/filepath"
	"testing"
)

func TestMultiFileServiceScopeBacksUpEveryReplacement(t *testing.T) {
	f := newVersionFixture(t)
	if err := f.defaults.MkdirAll("creality-bridge", 0770); err != nil {
		t.Fatal(err)
	}
	if err := f.target.MkdirAll("k2-unlocked-services", 0770); err != nil {
		t.Fatal(err)
	}
	var entries []setting
	for _, name := range []string{"creality-bridge.cfg", "creality-bridge.json"} {
		source := "creality-bridge/" + name
		target := "k2-unlocked-services/" + name
		writeConfig(t, f.defaults, source, "new "+name)
		writeConfig(t, f.target, target, "old "+name)
		entries = append(entries, setting{Source: source, Target: target})
	}
	if err := updateScope(f.defaults, f.target, f.storage, f.state, "K2Plus", "creality-bridge", entries, true); err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		expectConfig(t, f.target, entry.Target, "new "+filepath.Base(entry.Target))
	}
	backups, err := fs.ReadDir(f.backups.FS(), ".")
	if err != nil || len(backups) != 1 {
		t.Fatalf("backups %v %v", backups, err)
	}
	archive := readArchive(t, filepath.Join(f.backups.Name(), backups[0].Name()))
	for _, entry := range entries {
		if _, ok := archive["config/"+entry.Target]; !ok {
			t.Errorf("replaced %s without archiving previous contents", entry.Target)
		}
	}
}
