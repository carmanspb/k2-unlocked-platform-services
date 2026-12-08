// Package bootfile reads bounded boot inputs and publishes complete files.
package bootfile

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// ErrPrivateFile identifies files that fail the private root-ownership check.
var ErrPrivateFile = errors.New("must be private and root owned")

func Read(root *os.Root, name string, max int64, private bool) ([]byte, error) {
	file, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > max {
		return nil, fmt.Errorf("%s must be a regular file within the size limit", name)
	}
	stat := info.Sys().(*syscall.Stat_t)
	if private && (info.Mode().Perm() != 0600 || stat.Uid != 0 || stat.Nlink != 1) {
		return nil, fmt.Errorf("%s %w", name, ErrPrivateFile)
	}
	data, err := io.ReadAll(io.LimitReader(file, max+1))
	if int64(len(data)) > max {
		return nil, fmt.Errorf("%s exceeds the size limit", name)
	}
	return data, err
}

func Publish(root *os.Root, name string, data []byte, mode fs.FileMode, replace bool) error {
	dir := root
	if parent := filepath.Dir(name); parent != "." {
		var err error
		dir, err = OpenDir(root, parent)
		if err != nil {
			return err
		}
		defer dir.Close()
	}
	tmp := ".k2-publish-" + rand.Text()
	file, err := dir.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	defer dir.Remove(tmp)
	_, writeErr := file.Write(data)
	if err := errors.Join(writeErr, file.Sync(), file.Close()); err != nil {
		return err
	}
	base := filepath.Base(name)
	if replace {
		err = dir.Rename(tmp, base)
	} else {
		err = dir.Link(tmp, base)
	}
	if err != nil {
		return err
	}
	handle, err := dir.Open(".")
	if err != nil {
		return err
	}
	defer handle.Close()
	return handle.Sync()
}

// OpenDir opens a relative managed directory and rejects symbolic links. Comparing
// descriptors to the examined entry also catches a replacement during open.
func OpenDir(root *os.Root, name string) (*os.Root, error) {
	current := root
	for _, part := range strings.Split(name, string(os.PathSeparator)) {
		next, err := openChild(current, part)
		if current != root {
			current.Close()
		}
		if err != nil {
			return nil, err
		}
		current = next
	}
	return current, nil
}

func openChild(root *os.Root, name string) (*os.Root, error) {
	if name == "." || name == ".." || filepath.Base(name) != name {
		return nil, fmt.Errorf("expected a single directory name: %q", name)
	}
	before, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !before.IsDir() {
		return nil, fmt.Errorf("%s must be a directory", name)
	}
	child, err := root.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	after, err := child.Stat(".")
	if err != nil || !os.SameFile(before, after) {
		child.Close()
		return nil, fmt.Errorf("%s changed during open", name)
	}
	return child, nil
}
