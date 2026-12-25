package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/bootfile"
)

const (
	versionFile = "config-version"
	backupDir   = ".k2-unlocked/printer_data/config/backups"
)

var configVersionPattern = regexp.MustCompile(`^[0-9][0-9A-Za-z._+-]{0,127}$`)

func readVersion(root *os.Root, private bool) (string, error) {
	if private {
		info, err := root.Lstat(versionFile)
		if err == nil {
			stat := info.Sys().(*syscall.Stat_t)
			if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || stat.Nlink != 1 ||
				int(stat.Uid) != os.Geteuid() {
				return "", errors.New("unsafe applied config version file")
			}
		} else if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
	}
	data, err := bootfile.Read(root, versionFile, 256, false)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	version := strings.TrimSpace(string(data))
	if !configVersionPattern.MatchString(version) {
		return "", errors.New("invalid config version")
	}
	return version, nil
}

func openStateDir() (*os.Root, error) {
	root, err := os.OpenRoot("/")
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return openStateDirAt(root)
}

func openStateDirAt(root *os.Root) (*os.Root, error) {
	parent, err := bootfile.OpenDir(root, "var/lib")
	if err != nil {
		return nil, err
	}
	defer parent.Close()
	k2, err := privateStateDirectory(parent, "k2-unlocked")
	if err != nil {
		return nil, err
	}
	defer k2.Close()
	return privateStateDirectory(k2, "application-settings")
}

func privateStateDirectory(parent *os.Root, name string) (*os.Root, error) {
	if err := parent.Mkdir(name, 0700); err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, err
	}
	dir, err := bootfile.OpenDir(parent, name)
	if err != nil {
		return nil, err
	}
	info, err := dir.Stat(".")
	if err != nil {
		dir.Close()
		return nil, err
	}
	if int(info.Sys().(*syscall.Stat_t).Uid) != os.Geteuid() || info.Mode().Perm()&0022 != 0 {
		dir.Close()
		return nil, fmt.Errorf("unsafe state directory %s", name)
	}
	return dir, nil
}

func sameSetting(expected, actual fs.FileInfo) bool {
	if expected == nil || actual == nil || !actual.Mode().IsRegular() {
		return false
	}
	before, after := expected.Sys().(*syscall.Stat_t), actual.Sys().(*syscall.Stat_t)
	return os.SameFile(expected, actual) && expected.Size() == actual.Size() &&
		expected.ModTime().Equal(actual.ModTime()) && expected.Mode() == actual.Mode() &&
		before.Uid == after.Uid && before.Gid == after.Gid && before.Ctim == after.Ctim
}

func provisionVersioned(defaults, target, storage *os.Root, model string, entries []setting) error {
	version, err := readVersion(defaults, false)
	if err != nil {
		return err
	}
	if version == "" {
		return provision(defaults, target, model, entries)
	}
	state, err := openStateDir()
	if err != nil {
		return err
	}
	defer state.Close()
	return updateVersion(defaults, target, storage, state, model, entries, version, time.Now())
}

func updateVersion(defaults, target, storage, state *os.Root, model string, entries []setting, version string, now time.Time) error {
	lock, err := state.OpenFile(".lock", os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	previous, err := readVersion(state, true)
	if err != nil {
		return err
	}
	plan, err := planSettings(defaults, target, model, entries)
	if err != nil {
		return err
	}
	if previous == version {
		return applySettings(target, plan, false)
	}
	if err := preparePrinterUpdate(target, plan); err != nil {
		return err
	}
	backups, err := bootfile.OpenDir(storage, backupDir)
	if err != nil {
		return fmt.Errorf("open config backups directory: %w", err)
	}
	defer backups.Close()
	if err := backupPrinterConfigs(target, backups, previous, now); err != nil {
		return fmt.Errorf("back up printer configurations: %w", err)
	}
	if err := applySettings(target, plan, true); err != nil {
		return err
	}
	return bootfile.Publish(state, versionFile, []byte(version+"\n"), 0600, true)
}
