package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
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

func provision(defaults, target *os.Root, model string, entries []setting) error {
	if len(entries) == 0 || len(entries) > 256 {
		return errors.New("settings manifest must list 1 to 256 files")
	}
	sources := make([]string, len(entries))
	seen := make(map[string]bool)
	var total int
	for i, entry := range entries {
		source := strings.ReplaceAll(entry.Source, "{model}", model)
		if !validPath(source) || !validPath(entry.Target) || seen[entry.Target] {
			return fmt.Errorf("invalid or duplicate settings entry %q", entry.Target)
		}
		seen[entry.Target] = true
		sources[i] = source
		data, err := readRegular(defaults, source, maxDefault)
		if err != nil {
			return fmt.Errorf("verify bundled default: %w", err)
		}
		total += len(data)
		if total > 64<<20 {
			return errors.New("selected defaults exceed 64 MiB")
		}
	}
	for i, entry := range entries {
		existing, err := target.Lstat(entry.Target)
		if err == nil {
			if !existing.Mode().IsRegular() {
				return fmt.Errorf("settings path %q is not a regular file", entry.Target)
			}
			continue
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		content, err := readRegular(defaults, sources[i], maxDefault)
		if err != nil {
			return err
		}
		if err := install(target, entry.Target, content, nil); err != nil {
			return fmt.Errorf("install %q: %w", entry.Target, err)
		}
	}
	return nil
}

func install(root *os.Root, name string, content []byte, owner *syscall.Stat_t) error {
	parent := root
	if dir := filepath.Dir(name); dir != "." {
		var err error
		parent, err = bootfile.OpenDir(root, dir)
		if err != nil {
			return err
		}
		defer parent.Close()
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
	modeErr := f.Chmod(0660)
	_, writeErr := f.Write(content)
	syncErr := f.Sync()
	if err := errors.Join(modeErr, writeErr, syncErr, f.Close()); err != nil {
		return err
	}
	if err := parent.Link(temp, filepath.Base(name)); err != nil {
		if errors.Is(err, fs.ErrExist) {
			info, statErr := parent.Lstat(filepath.Base(name))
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
	mount := flag.String("mount", udisk.Mount, "UDISK mount")
	device := flag.String("device", udisk.Device, "expected UDISK block device")
	flag.Parse()

	model, err := modelAt(*socket)
	if err != nil {
		return err
	}
	defaults, err := os.OpenRoot(*defaultPath)
	if err != nil {
		return err
	}
	defer defaults.Close()
	data, err := readRegular(defaults, "settings.json", 64<<10)
	if err != nil {
		return err
	}
	var entries []setting
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&entries); err != nil {
		return err
	}
	if decoder.Decode(new(any)) != io.EOF {
		return errors.New("unexpected content after settings manifest")
	}
	storage, err := udisk.Open(*mount, *device)
	if err != nil {
		return err
	}
	defer storage.Close()
	target, err := bootfile.OpenDir(storage, ".k2-unlocked/printer_data/config/printer")
	if err != nil {
		return err
	}
	defer target.Close()
	if err := provision(defaults, target, model, entries); err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.Target == "klipper/cfs.cfg" {
			return importCFSState(storage)
		}
	}
	return nil
}

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}
