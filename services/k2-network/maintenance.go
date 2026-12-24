package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/bootfile"
	"github.com/carmanspb/k2-unlocked-platform-services/internal/udisk"
)

// RAM maintenance runs independently of OpenRC and the K2 System socket.
// Only the caller starts network daemons after all preparation succeeds.
func runMaintenance() error {
	storage, err := udisk.Open(udisk.Mount, udisk.Device)
	if err != nil {
		return fmt.Errorf("verify maintenance UDISK: %w", err)
	}
	defer storage.Close()
	return prepareMaintenance(storage, "/run/k2-unlocked")
}

func prepareMaintenance(storage *os.Root, path string) error {
	secrets, err := bootfile.OpenDir(storage, sshStorage)
	if err != nil {
		return fmt.Errorf("open saved SSH credentials: %w", err)
	}
	defer secrets.Close()
	if err := os.Mkdir(path, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	parent, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer parent.Close()
	dst, err := bootfile.OpenDir(parent, filepath.Base(path))
	if err != nil {
		return err
	}
	defer dst.Close()
	info, err := dst.Stat(".")
	if err != nil {
		return err
	}
	if info.Mode().Perm()&0022 != 0 || info.Sys().(*syscall.Stat_t).Uid != 0 {
		return errors.New("unsafe maintenance runtime directory")
	}
	if err := prepareSSH(secrets, dst, filepath.Join(path, "ssh"), sshSeeds{}); err != nil {
		return err
	}
	if err := bootfile.Publish(dst, "interfaces", []byte("auto lo\niface lo inet loopback\n"), 0600, true); err != nil {
		return err
	}
	return prepareWiFi(storage, dst, path, true)
}
