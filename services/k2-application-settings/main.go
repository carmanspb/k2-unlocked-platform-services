package main

import (
	"context"
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/bootfile"
	"github.com/carmanspb/k2-unlocked-platform-services/internal/control"
	"github.com/carmanspb/k2-unlocked-platform-services/internal/udisk"
)

const maxDefault = 8 << 20

type setting struct {
	Source string
	Target string
}

func readRegular(root *os.Root, name string, limit int64) ([]byte, error) {
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > limit {
		return nil, fmt.Errorf("%q must be a regular file within the size limit", name)
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%q exceeds the size limit", name)
	}
	return data, err
}

func modelAt(socket string) (string, error) {
	var response struct{ Model string }
	if err := control.Call(context.Background(), socket, "factory.model", &response); err != nil {
		return "", err
	}
	switch response.Model {
	case "K2Plus", "K2Pro":
		return response.Model, nil
	default:
		return "", errors.New("k2-system did not return a supported factory model")
	}
}

func validPath(name string) bool {
	return name != "." && fs.ValidPath(name) && !strings.ContainsAny(name, "\\{}\x00")
}

type plannedSetting struct {
	name     string
	content  []byte
	existing fs.FileInfo
}

func planSettings(defaults, target *os.Root, model string, entries []setting) ([]plannedSetting, error) {
	if len(entries) == 0 || len(entries) > 256 {
		return nil, errors.New("settings manifest must list 1 to 256 files")
	}
	plan := make([]plannedSetting, 0, len(entries))
	seen := make(map[string]bool)
	var total int
	for _, entry := range entries {
		source := strings.ReplaceAll(entry.Source, "{model}", model)
		if !validPath(source) || !validPath(entry.Target) || seen[entry.Target] {
			return nil, fmt.Errorf("invalid or duplicate settings entry %q", entry.Target)
		}
		seen[entry.Target] = true
		content, err := bootfile.Read(defaults, source, maxDefault, false)
		if err != nil {
			return nil, fmt.Errorf("verify bundled default: %w", err)
		}
		total += len(content)
		if total > 64<<20 {
			return nil, errors.New("selected defaults exceed 64 MiB")
		}
		parent, closeParent, err := settingParent(target, entry.Target)
		if err != nil {
			return nil, err
		}
		info, err := parent.Lstat(filepath.Base(entry.Target))
		closeParent()
		if err == nil && !info.Mode().IsRegular() {
			return nil, fmt.Errorf("settings path %q is not a regular file", entry.Target)
		}
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		plan = append(plan, plannedSetting{entry.Target, content, info})
	}
	return plan, nil
}

func settingParent(root *os.Root, name string) (*os.Root, func(), error) {
	if dir := filepath.Dir(name); dir != "." {
		parent, err := bootfile.OpenDir(root, dir)
		if err != nil {
			return nil, nil, err
		}
		return parent, func() { parent.Close() }, nil
	}
	return root, func() {}, nil
}

func applySettings(target *os.Root, plan []plannedSetting, replace bool) error {
	for _, entry := range plan {
		if entry.existing != nil && (!replace || entry.name == "k2-unlocked-services/timelapse.cfg") {
			continue
		}
		if err := installSetting(target, entry.name, entry.content, nil, entry.existing, replace); err != nil {
			return fmt.Errorf("install %q: %w", entry.name, err)
		}
	}
	return nil
}

func provision(defaults, target *os.Root, model string, entries []setting) error {
	plan, err := planSettings(defaults, target, model, entries)
	if err != nil {
		return err
	}
	return applySettings(target, plan, false)
}

func install(root *os.Root, name string, content []byte, owner *syscall.Stat_t) error {
	return installSetting(root, name, content, owner, nil, false)
}

func installSetting(root *os.Root, name string, content []byte, owner *syscall.Stat_t, existing fs.FileInfo, replace bool) error {
	parent, closeParent, err := settingParent(root, name)
	if err != nil {
		return err
	}
	defer closeParent()
	mode := fs.FileMode(0660)
	if existing != nil {
		owner = existing.Sys().(*syscall.Stat_t)
		mode = existing.Mode().Perm()
	}
	temp := ".k2-setting-" + rand.Text()
	f, err := parent.OpenFile(temp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
	if err != nil {
		return err
	}
	defer parent.Remove(temp)
	if owner != nil {
		if err := f.Chown(int(owner.Uid), int(owner.Gid)); err != nil {
			f.Close()
			return err
		}
	}
	modeErr := f.Chmod(mode)
	_, writeErr := f.Write(content)
	syncErr := f.Sync()
	if err := errors.Join(modeErr, writeErr, syncErr, f.Close()); err != nil {
		return err
	}
	base := filepath.Base(name)
	if existing != nil {
		current, err := parent.Lstat(base)
		if err != nil || !sameSetting(existing, current) {
			return fmt.Errorf("settings path %q changed during update", name)
		}
		if err := parent.Rename(temp, base); err != nil {
			return err
		}
	} else if err := parent.Link(temp, base); err != nil {
		if !replace && errors.Is(err, fs.ErrExist) {
			info, statErr := parent.Lstat(base)
			if statErr == nil && info.Mode().IsRegular() {
				return nil
			}
		}
		return err
	}
	dir, err := parent.Open(".")
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func run() error {
	socket := flag.String("socket", control.Socket, "system API socket")
	defaultPath := flag.String("defaults", "/etc/k2-unlocked/defaults", "bundled defaults directory")
	scope := flag.String("scope", "", "apply only this package settings scope")
	mount := flag.String("mount", udisk.Mount, "UDISK mount")
	device := flag.String("device", udisk.Device, "expected UDISK block device")
	merge := flag.String("merge-printer", "", "merge stdin calibration into a firmware printer template")
	mergeSettings := flag.String("merge-settings", "", "merge supported settings from stdin for printer.cfg, printer-overrides.cfg, cartographer.cfg or print-watch.cfg; also creality-bridge.cfg")
	mergeTemplate := flag.String("merge-template", "", "target model template for -merge-settings")
	flag.Parse()
	mergeLegacy, mergeManaged := false, false
	flag.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "merge-printer":
			mergeLegacy = true
		case "merge-settings", "merge-template":
			mergeManaged = true
		}
	})
	if mergeManaged || mergeLegacy {
		if flag.NArg() != 0 || (mergeManaged && mergeLegacy) {
			return errors.New("choose exactly one firmware settings merge mode")
		}
		if mergeLegacy {
			return mergeFirmwarePrinter(os.Stdin, os.Stdout, *merge)
		}
		return mergeFirmwareSettings(os.Stdin, os.Stdout, *mergeSettings, *mergeTemplate)
	}

	model, err := modelAt(*socket)
	if err != nil {
		return err
	}
	defaults, err := os.OpenRoot(*defaultPath)
	if err != nil {
		return err
	}
	defer defaults.Close()
	manifests, err := loadScopes(defaults, *scope)
	if err != nil {
		return err
	}
	var entries []setting
	if len(manifests) == 0 {
		entries, err = readEntries(defaults, "settings.json")
		if err != nil {
			return err
		}
	} else if *scope == "" {
		// Older packages may not own a manifest yet. Keep their legacy mappings.
		legacy, err := readEntries(defaults, "settings.json")
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		entries = remainingLegacy(legacy, manifests)
	}
	storage, err := udisk.Open(*mount, *device)
	if err != nil {
		return err
	}
	defer storage.Close()
	target, err := bootfile.OpenDir(storage, ".k2-unlocked/printer_data/config")
	if err != nil {
		return err
	}
	defer target.Close()
	if err := migrateLegacyConfig(target, storage); err != nil {
		return fmt.Errorf("migrate configuration layout: %w", err)
	}
	if err := migrateServiceConfig(target, storage); err != nil {
		return fmt.Errorf("migrate service settings: %w", err)
	}
	if len(manifests) == 0 {
		if err := provisionVersioned(defaults, target, storage, model, entries); err != nil {
			return err
		}
	} else {
		if len(entries) > 0 {
			if err := provisionVersioned(defaults, target, storage, model, entries); err != nil {
				return err
			}
		}
		if err := provisionScoped(defaults, target, storage, model, *scope, manifests); err != nil {
			return err
		}
	}
	return nil
}

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}
