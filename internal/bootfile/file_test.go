package bootfile

import (
	"errors"
	"os"
	"testing"
)

func TestPublishWithoutReplacingAndRejectSymlinks(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.Mkdir("actual", 0700); err != nil {
		t.Fatal(err)
	}
	if err := root.Symlink("actual", "alias"); err != nil {
		t.Fatal(err)
	}
	if err := Publish(root, "alias/key", []byte("key"), 0600, false); err == nil {
		t.Fatal("published into a symlinked path")
	}
	if err := Publish(root, "actual/key", []byte("old"), 0600, false); err != nil {
		t.Fatal(err)
	}
	if err := Publish(root, "actual/key", []byte("new"), 0600, false); !errors.Is(err, os.ErrExist) {
		t.Fatalf("publishing existing file returned %v", err)
	}
	old, err := Read(root, "actual/key", 3, false)
	if err != nil || string(old) != "old" {
		t.Fatalf("previous file = %q, %v", old, err)
	}
	if _, err := Read(root, "actual/key", 2, false); err == nil {
		t.Fatal("size limit was not enforced")
	}
}

func TestReadClassifiesPrivatePermissionFailure(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.WriteFile("profile", []byte("synthetic"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := root.Chmod("profile", 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(root, "profile", 64, true); !errors.Is(err, ErrPrivateFile) {
		t.Fatalf("expected private file error, got %v", err)
	}
}
