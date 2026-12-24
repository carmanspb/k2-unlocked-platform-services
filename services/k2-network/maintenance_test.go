package main

import (
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMaintenanceIsStandalone(t *testing.T) {
	args, flags := os.Args, flag.CommandLine
	t.Cleanup(func() { os.Args, flag.CommandLine = args, flags })
	for _, extra := range []string{"-ssh-only", "-password-hash=/dev/null", "-mount=/tmp", "extra"} {
		flag.CommandLine = flag.NewFlagSet("k2-network", flag.ContinueOnError)
		os.Args = []string{"k2-network", "-maintenance", extra}
		if err := run(); err == nil || !strings.Contains(err.Error(), "must be used alone") {
			t.Errorf("accepted %s or unexpected error: %v", extra, err)
		}
	}
}

func TestMaintenanceRequiresSavedCredentials(t *testing.T) {
	storage := profileRoot(t)
	path := filepath.Join(t.TempDir(), "runtime")
	if err := prepareMaintenance(storage, path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing private directory: %v", err)
	}
	if _, err := loadHash(storage, nil); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing password hash: %v", err)
	}
	if os.Geteuid() != 0 {
		return
	}
	if err := storage.MkdirAll(sshStorage, 0700); err != nil {
		t.Fatal(err)
	}
	if err := prepareMaintenance(storage, path); !errors.Is(err, os.ErrNotExist) || !strings.Contains(err.Error(), "host key") {
		t.Fatalf("missing saved host key: %v", err)
	}
	files, err := os.ReadDir(filepath.Join(storage.Name(), sshStorage))
	if err != nil || len(files) != 0 {
		t.Fatalf("unexpected credential writes: %v, %v", files, err)
	}
}

func TestMaintenanceRequiresRadioAndSavedProfile(t *testing.T) {
	storage, dst := profileRoot(t), profileRoot(t)
	if err := prepareWiFi(storage, dst, dst.Name(), true); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing radio: %v", err)
	}
	if err := prepareWiFi(storage, dst, dst.Name(), false); err != nil {
		t.Fatalf("normal boot requires a radio: %v", err)
	}
	if profile, err := runtimeWiFiProfile(storage, "US", true); !errors.Is(err, os.ErrNotExist) || profile != nil {
		t.Fatalf("missing profile: %v", err)
	}
	dir := filepath.Dir(savedWiFiProfile)
	if err := storage.MkdirAll(filepath.Dir(dir), 0700); err != nil {
		t.Fatal(err)
	}
	if err := storage.Symlink(".", dir); err != nil {
		t.Fatal(err)
	}
	if _, err := runtimeWiFiProfile(storage, "US", true); err == nil || errors.Is(err, os.ErrNotExist) {
		t.Fatalf("did not reject symlinked profile directory: %v", err)
	}
}
