package main

import (
	"os"
	"testing"
)

func TestTimelapseSetting(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.Mkdir(".k2-unlocked", 0711); err != nil {
		t.Fatal(err)
	}
	for _, enabled := range []bool{false, true, true, false, false} {
		if _, err := timelapseSetting(root, &enabled); err != nil {
			t.Fatal(err)
		}
		got, err := timelapseSetting(root, nil)
		if err != nil || got.(map[string]bool)["enabled"] != enabled {
			t.Fatal(got, err)
		}
	}
}
