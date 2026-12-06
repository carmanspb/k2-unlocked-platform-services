package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMissingPackagedSSHPasswordNamesFailingInput(t *testing.T) {
	secrets, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer secrets.Close()
	path := filepath.Join(t.TempDir(), "root-password.sha512")
	_, err = loadHash(secrets, path)
	if !errors.Is(err, os.ErrNotExist) || !strings.Contains(err.Error(), "read packaged password hash "+path) {
		t.Fatalf("incorrect diagnostic for missing packaged password: %v", err)
	}
}

func TestFreshHostKeyIsReadAfterSeeding(t *testing.T) {
	var saved []byte
	key, err := readOrSeedHostKey(func() ([]byte, error) {
		if saved == nil {
			return nil, os.ErrNotExist
		}
		return saved, nil
	}, func() error {
		saved = []byte("synthetic host key")
		return nil
	})
	if err != nil || string(key) != "synthetic host key" {
		t.Fatalf("generated key was not recovered: %q, %v", key, err)
	}
}

func TestPrepareInterfaces(t *testing.T) {
	src, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	dst, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer dst.Close()
	baseline := []byte("auto lo\niface lo inet loopback\n")
	if err := src.WriteFile("interfaces", baseline, 0644); err != nil {
		t.Fatal(err)
	}
	if err := prepareInterfaces(src, dst, false); err != nil {
		t.Fatal(err)
	}
	if err := src.WriteFile("interfaces", nil, 0644); err != nil {
		t.Fatal(err)
	}
	if err := prepareInterfaces(src, dst, false); err == nil {
		t.Fatal("empty profile accepted")
	}
	got, err := dst.ReadFile("interfaces")
	if err != nil || string(got) != string(baseline) {
		t.Fatalf("baseline = %q, %v", got, err)
	}
}

func TestShadowFor(t *testing.T) {
	hash := "$6$salt$" + strings.Repeat("A", 86)
	if !validHash.MatchString(hash) || validHash.MatchString("$6$not-valid") {
		t.Fatal("password hash validation differs from the SHA-512 crypt format")
	}
	const root = "root:!:0:0:99999:7:::\n"
	const other = "daemon:!:0:0:99999:7:::\n"
	got, err := shadowFor([]byte(root+other), hash)
	if err != nil || string(got) != strings.Replace(root, "!", hash, 1)+other {
		t.Fatalf("invalid prepared shadow: %v", err)
	}
	for _, data := range []string{other, root + root, "root:invalid"} {
		if _, err := shadowFor([]byte(data), hash); err == nil {
			t.Fatal("accepted invalid shadow file")
		}
	}
}
