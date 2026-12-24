package main

import (
	"os"
	"testing"
)

func TestRestoreTool(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.Mkdir(managedRoot, 0711); err != nil {
		t.Fatal(err)
	}
	const name = "k2-switch.py"
	const path = managedRoot + "/tools/" + name
	for _, v := range []string{"first", "second", "second", "deleted"} {
		if v == "deleted" {
			if err := root.Remove(path); err != nil {
				t.Fatal(err)
			}
		}
		if err := restoreTool(root, name, []byte(v)); err != nil {
			t.Fatal(err)
		}
		if got, err := root.ReadFile(path); err != nil || string(got) != v {
			t.Fatal(string(got), err)
		}
	}
	if err := root.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := root.Symlink("other", path); err != nil {
		t.Fatal(err)
	}
	if err := restoreTool(root, name, []byte("no")); err == nil {
		t.Fatal("accepted symlink")
	}
}
