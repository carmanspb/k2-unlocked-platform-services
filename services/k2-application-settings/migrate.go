package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"sort"
	"strings"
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

func migrateLegacyBackups(config, storage *os.Root) error {
	info, err := config.Lstat("backups")
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("legacy backups path is not a directory")
	}
	old, err := bootfile.OpenDir(config, "backups")
	if err != nil {
		return err
	}
	defer old.Close()
	newDir, err := bootfile.OpenDir(storage, backupDir)
	if err != nil {
		return err
	}
	defer newDir.Close()
	listing, err := old.Open(".")
	if err != nil {
		return err
	}
	entries, err := listing.ReadDir(-1)
	listing.Close()
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !entry.Type().IsRegular() {
			return fmt.Errorf("unsupported legacy backup %s", entry.Name())
		}
		if _, err := newDir.Lstat(entry.Name()); err == nil {
			return fmt.Errorf("backup %s already exists", entry.Name())
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	for _, entry := range entries {
		if err := storage.Rename(
			".k2-unlocked/printer_data/config/backups/"+entry.Name(),
			backupDir+"/"+entry.Name()); err != nil {
			return err
		}
	}
	return config.Remove("backups")
}
