package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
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
	components := []string{"klipper", "moonraker", "touchscreen", "camera", "creality-bridge"}
	type move struct{ from, to string }
	var moves []move
	for _, component := range components {
		childInfo, err := legacy.Lstat(component)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if !childInfo.IsDir() {
			return fmt.Errorf("legacy %s config is not a directory", component)
		}
		child, err := bootfile.OpenDir(legacy, component)
		if err != nil {
			return err
		}
		file, err := child.Open(".")
		if err != nil {
			child.Close()
			return err
		}
		entries, err := file.ReadDir(-1)
		file.Close()
		child.Close()
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if !entry.Type().IsRegular() {
				return fmt.Errorf("unsupported legacy config entry %s/%s", component, entry.Name())
			}
			destination := entry.Name()
			if component != "klipper" && component != "moonraker" {
				destination = path.Join(component, destination)
			}
			moves = append(moves, move{path.Join("printer", component, entry.Name()), destination})
		}
	}
	rootFile, err := legacy.Open(".")
	if err != nil {
		return err
	}
	rootEntries, err := rootFile.ReadDir(-1)
	rootFile.Close()
	if err != nil {
		return err
	}
	for _, entry := range rootEntries {
		known := false
		for _, component := range components {
			known = known || entry.Name() == component
		}
		if !known {
			return fmt.Errorf("unexpected legacy printer config entry %s", entry.Name())
		}
	}
	seen := map[string]bool{}
	for _, item := range moves {
		if seen[item.to] {
			return fmt.Errorf("duplicate destination %s", item.to)
		}
		seen[item.to] = true
		if _, err := config.Lstat(item.to); err == nil {
			return fmt.Errorf("new config path %s already exists", item.to)
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	if len(moves) != 0 {
		backups, err := bootfile.OpenDir(storage, backupDir)
		if err != nil {
			return err
		}
		defer backups.Close()
		if err := backupConfigTree(legacy, backups, "layout-migration", "printer", time.Now()); err != nil {
			return fmt.Errorf("back up legacy settings: %w", err)
		}
	}
	for _, item := range moves {
		if err := config.Rename(item.from, item.to); err != nil {
			return err
		}
	}
	for _, component := range components {
		if _, err := legacy.Lstat(component); err == nil {
			if err := legacy.Remove(component); err != nil {
				return err
			}
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return config.Remove("printer")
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
