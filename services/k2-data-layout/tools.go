package main

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"syscall"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/bootfile"
)

func restoreTools(root *os.Root) error {
	var failures []error
	for name, source := range map[string]string{
		"k2-switch.py":  "/usr/bin/k2-switch",
		"k2-cleanup.py": "/usr/libexec/k2-unlocked/k2-cleanup.py",
	} {
		data, err := os.ReadFile(source)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err == nil {
			err = restoreTool(root, name, data)
		}
		if err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

func protected(info fs.FileInfo) bool {
	return info.Sys().(*syscall.Stat_t).Uid == uint32(os.Geteuid()) && info.Mode().Perm()&0022 == 0
}

func restoreTool(root *os.Root, name string, data []byte) error {
	base, err := bootfile.OpenDir(root, managedRoot)
	if err != nil {
		return err
	}
	defer base.Close()
	if info, err := base.Stat("."); err != nil || !protected(info) {
		return errors.New("unsafe firmware directory")
	}
	if err := base.Mkdir("tools", 0755); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	dir, err := bootfile.OpenDir(base, "tools")
	if err != nil {
		return err
	}
	defer dir.Close()
	if info, err := dir.Stat("."); err != nil || !protected(info) {
		return errors.New("unsafe tools directory")
	}
	info, err := dir.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return bootfile.Publish(dir, name, data, 0644, false)
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || !protected(info) || info.Sys().(*syscall.Stat_t).Nlink != 1 {
		return errors.New("unsafe existing firmware tool")
	}
	if info.Size() == int64(len(data)) {
		old, err := bootfile.Read(dir, name, int64(len(data)), false)
		if err != nil {
			return err
		}
		if bytes.Equal(old, data) {
			return nil
		}
	}
	return bootfile.Publish(dir, name, data, 0644, true)
}
