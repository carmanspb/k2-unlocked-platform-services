package main

import (
	"errors"
	"fmt"
	"os"
	"syscall"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/bootfile"
)

const wifiDirectory = ".k2-unlocked/system/platform/wifi"
const stagedRadio = "radio.staged"
const installedRadio = "radio"

// The installer publishes a complete, synced directory. Moving it within
// UDISK installs the bundle and consumes staging in one operation.
func importRadio(root *os.Root) error {
	wifi, err := bootfile.OpenDir(root, wifiDirectory)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer wifi.Close()
	if _, err := wifi.Lstat(installedRadio); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	staged, err := wifi.Lstat(stagedRadio)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !staged.IsDir() || staged.Mode().Perm() != 0700 ||
		staged.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return fmt.Errorf("%s must be a private directory owned by the service user", stagedRadio)
	}
	parent, err := wifi.Open(".")
	if err != nil {
		return err
	}
	defer parent.Close()
	if err := wifi.Rename(stagedRadio, installedRadio); err != nil {
		return err
	}
	return parent.Sync()
}
