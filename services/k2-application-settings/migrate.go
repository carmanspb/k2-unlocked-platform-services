package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/bootfile"
)

// migrateLegacyConfig moves the previous component tree into Moonraker's config
// root. Preflight and a verified archive precede the first rename. Each rename
// is atomic on UDISK, so an interrupted migration can resume on the next boot.
func migrateLegacyConfig(config, storage *os.Root) error {
	if err := migrateLegacyBackups(config, storage); err != nil {
		return err
	}
	info, err := config.Lstat("printer")
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("legacy printer config path is not a directory")
	}
	legacy, err := bootfile.OpenDir(config, "printer")
	if err != nil {
		return err
	}
	defer legacy.Close()
	plan := legacyMovePlan{config: config}
	entries, err := readDirectory(config, "printer")
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		destination := name
		if name == "klipper" || name == "moonraker" {
			destination = "."
		}
		if err := plan.entry(path.Join("printer", name), destination); err != nil {
			return err
		}
	}
	for i, item := range plan.moves {
		for _, earlier := range plan.moves[:i] {
			if item.to == earlier.to || strings.HasPrefix(item.to, earlier.to+"/") ||
				strings.HasPrefix(earlier.to, item.to+"/") {
				return fmt.Errorf("conflicting config destination %s", item.to)
			}
		}
	}
	if len(plan.moves) != 0 {
		backups, err := bootfile.OpenDir(storage, backupDir)
		if err != nil {
			return err
		}
		defer backups.Close()
		if err := backupConfigTree(legacy, backups, "layout-migration", "printer", time.Now()); err != nil {
			return fmt.Errorf("back up legacy settings: %w", err)
		}
	}
	for _, item := range plan.moves {
		if err := config.Rename(item.from, item.to); err != nil {
			return err
		}
	}
	sort.Slice(plan.cleanup, func(i, j int) bool { return len(plan.cleanup[i]) > len(plan.cleanup[j]) })
	for _, directory := range plan.cleanup {
		if err := config.Remove(directory); err != nil {
			return err
		}
	}
	return config.Remove("printer")
}

// Move known native service settings into their shared editor directory.
// Preserve unknown files in the old directories for manual review.
func migrateServiceConfig(config, storage *os.Root) error {
	files := []legacyMove{
		{"creality-bridge/creality-bridge.json", "k2-unlocked-services/creality-bridge.json"},
	}
	var moves []legacyMove
	for _, item := range files {
		info, err := config.Lstat(item.from)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("unsupported service setting %s", item.from)
		}
		if _, err := config.Lstat(item.to); err == nil {
			return fmt.Errorf("new service setting %s already exists", item.to)
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		moves = append(moves, item)
	}
	if len(moves) == 0 {
		return nil
	}
	newDir, err := bootfile.OpenDir(config, "k2-unlocked-services")
	if err != nil {
		return err
	}
	defer newDir.Close()
	backups, err := bootfile.OpenDir(storage, backupDir)
	if err != nil {
		return err
	}
	defer backups.Close()
	oldDirs := map[string]bool{"creality-bridge": true}
	if err := backupConfigTreeSelected(config, backups, "service-layout", "config", time.Now(),
		func(name string) bool { return oldDirs[name] }); err != nil {
		return fmt.Errorf("back up service settings: %w", err)
	}
	for _, item := range moves {
		if err := config.Rename(item.from, item.to); err != nil {
			return err
		}
	}
	for name := range oldDirs {
		entries, err := readDirectory(config, name)
		if err == nil && len(entries) == 0 {
			if err := config.Remove(name); err != nil {
				return err
			}
		}
	}
	return nil
}

type legacyMove struct{ from, to string }

type legacyMovePlan struct {
	config  *os.Root
	moves   []legacyMove
	cleanup []string
}

func readDirectory(root *os.Root, name string) ([]os.DirEntry, error) {
	dir, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	return dir.ReadDir(-1)
}

func (plan *legacyMovePlan) entry(from, to string) error {
	info, err := plan.config.Lstat(from)
	if err != nil {
		return err
	}
	destination, err := plan.config.Lstat(to)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if info.Mode().IsRegular() {
		if err == nil {
			return fmt.Errorf("new config path %s already exists", to)
		}
		plan.moves = append(plan.moves, legacyMove{from, to})
		return nil
	}
	if !info.IsDir() {
		return fmt.Errorf("unsupported legacy config entry %s", from)
	}
	if err == nil && !destination.IsDir() {
		return fmt.Errorf("new config path %s is not a directory", to)
	}
	if errors.Is(err, fs.ErrNotExist) {
		// Moving the whole directory preserves its ownership, mode and any
		// nested user files. The verified backup rejects unsupported entries.
		plan.moves = append(plan.moves, legacyMove{from, to})
		return nil
	}
	entries, err := readDirectory(plan.config, from)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if err := plan.entry(path.Join(from, entry.Name()), path.Join(to, entry.Name())); err != nil {
			return err
		}
	}
	plan.cleanup = append(plan.cleanup, from)
	return nil
}

// APK hooks can run before OpenRC has applied the new layout. The sticky
// bit protects owner-created archives alongside runtime config backups.
func prepareBackups(config *os.Root) (*os.Root, error) {
	parent, err := config.Stat(".")
	if err != nil {
		return nil, err
	}
	if err := config.Mkdir("backups", 0700); err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, err
	}
	dir, err := bootfile.OpenDir(config, "backups")
	if err != nil {
		return nil, err
	}
	info, err := dir.Stat(".")
	if err != nil || !safeBackupDirectory(info) {
		dir.Close()
		return nil, errors.Join(err, errors.New("unsafe config backups directory"))
	}
	if err := dir.Chown(".", -1, int(parent.Sys().(*syscall.Stat_t).Gid)); err != nil {
		dir.Close()
		return nil, err
	}
	if err := dir.Chmod(".", sharedBackupMode); err != nil {
		dir.Close()
		return nil, err
	}
	return dir, nil
}

func migrateLegacyBackups(config, storage *os.Root) error {
	dest, err := prepareBackups(config)
	if err != nil {
		return err
	}
	defer dest.Close()
	const previous = ".k2-unlocked/printer_data/backups"
	old, err := bootfile.OpenDir(storage, previous)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer old.Close()
	entries, err := legacyArchives(old, dest)
	if err != nil || len(entries) == 0 {
		return err
	}
	// Both parent directories are writable by other services. Pin the two
	// private archive directories rather than resolving them again per file.
	from, err := old.Open(".")
	if err != nil {
		return err
	}
	defer from.Close()
	to, err := dest.Open(".")
	if err != nil {
		return err
	}
	defer to.Close()
	for _, name := range entries {
		if err := syscall.Renameat(int(from.Fd()), name, int(to.Fd()), name); err != nil {
			return err
		}
	}
	return errors.Join(to.Sync(), from.Sync())
}

func legacyArchives(old, dest *os.Root) ([]string, error) {
	info, err := old.Stat(".")
	if err != nil {
		return nil, err
	}
	if int(info.Sys().(*syscall.Stat_t).Uid) != os.Geteuid() || info.Mode().Perm()&0022 != 0 {
		return nil, errors.New("unsafe legacy backup directory")
	}
	entries, err := readDirectory(old, ".")
	if err != nil {
		return nil, err
	}
	var names []string
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".tar.gz") {
			continue
		}
		file, err := old.Lstat(name)
		if err != nil {
			return nil, err
		}
		owner := file.Sys().(*syscall.Stat_t)
		if !file.Mode().IsRegular() || int(owner.Uid) != os.Geteuid() || file.Mode().Perm()&0022 != 0 || owner.Nlink != 1 {
			return nil, fmt.Errorf("unsupported legacy backup %s", name)
		}
		if _, err := dest.Lstat(name); err == nil {
			return nil, fmt.Errorf("backup %s already exists", name)
		} else if !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		names = append(names, name)
	}
	return names, nil
}
