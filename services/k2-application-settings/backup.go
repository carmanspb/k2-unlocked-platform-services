package main

import (
	"archive/tar"
	"compress/gzip"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/bootfile"
)

type archiveEntry struct {
	typeflag byte
	digest   [sha256.Size]byte
}

const sharedBackupMode = fs.ModeSetgid | fs.ModeSticky | 0770

func safeBackupDirectory(info fs.FileInfo) bool {
	mode := info.Mode()
	return int(info.Sys().(*syscall.Stat_t).Uid) == os.Geteuid() &&
		(mode.Perm()&0022 == 0 || mode == fs.ModeDir|sharedBackupMode)
}

func archiveTree(root *os.Root, prefix string, writer *tar.Writer, contents map[string]archiveEntry, include func(string) bool) (int, error) {
	directory, err := root.Open(".")
	if err != nil {
		return 0, err
	}
	entries, err := directory.ReadDir(-1)
	if err := errors.Join(err, directory.Close()); err != nil {
		return 0, err
	}
	files := 0
	for _, entry := range entries {
		if prefix == "config" && entry.Name() == "backups" {
			continue
		}
		// Legacy trees can contain a registration key before the bridge imports it.
		lower := strings.ToLower(entry.Name())
		if strings.HasSuffix(lower, ".tk") || lower == "moonraker.secrets" || lower == ".moonraker.secrets" {
			continue
		}
		if include != nil && !include(entry.Name()) {
			continue
		}
		name := prefix + "/" + entry.Name()
		info, err := root.Lstat(entry.Name())
		if err != nil {
			return 0, err
		}
		switch {
		case info.IsDir():
			count, err := archiveDirectory(root, entry.Name(), name, writer, contents)
			if err != nil {
				return 0, err
			}
			files += count
		case info.Mode().IsRegular():
			digest, err := archiveFile(root, entry.Name(), name, writer, info)
			if err != nil {
				return 0, err
			}
			contents[name] = archiveEntry{typeflag: tar.TypeReg, digest: digest}
			files++
		default:
			return 0, fmt.Errorf("unsupported printer config archive entry %q", name)
		}
	}
	return files, nil
}

func archiveDirectory(root *os.Root, child, name string, writer *tar.Writer, contents map[string]archiveEntry) (int, error) {
	dir, err := bootfile.OpenDir(root, child)
	if err != nil {
		return 0, err
	}
	defer dir.Close()
	info, err := dir.Stat(".")
	if err != nil {
		return 0, err
	}
	header, err := tar.FileInfoHeader(info, "")
	if err != nil {
		return 0, err
	}
	header.Name = name + "/"
	if err := writer.WriteHeader(header); err != nil {
		return 0, err
	}
	contents[header.Name] = archiveEntry{typeflag: tar.TypeDir}
	return archiveTree(dir, name, writer, contents, nil)
}

func archiveFile(root *os.Root, child, name string, writer *tar.Writer, expected os.FileInfo) ([sha256.Size]byte, error) {
	var digest [sha256.Size]byte
	file, err := root.OpenFile(child, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return digest, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !sameSetting(expected, info) || info.Sys().(*syscall.Stat_t).Nlink != 1 {
		return digest, fmt.Errorf("printer config %q changed during backup", name)
	}
	header, err := tar.FileInfoHeader(info, "")
	if err != nil {
		return digest, err
	}
	header.Name = name
	if err := writer.WriteHeader(header); err != nil {
		return digest, err
	}
	hash := sha256.New()
	if _, err := io.CopyN(io.MultiWriter(writer, hash), file, info.Size()); err != nil {
		return digest, err
	}
	after, err := file.Stat()
	if err != nil || !sameSetting(info, after) {
		return digest, fmt.Errorf("printer config %q changed during backup", name)
	}
	copy(digest[:], hash.Sum(nil))
	return digest, nil
}

func verifyBackup(root *os.Root, name string, expected map[string]archiveEntry) error {
	file, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer file.Close()
	compressed, err := gzip.NewReader(file)
	if err != nil {
		return err
	}
	defer compressed.Close()
	reader := tar.NewReader(compressed)
	seen := make(map[string]bool)
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		entry, ok := expected[header.Name]
		if !ok || seen[header.Name] || entry.typeflag != header.Typeflag {
			return errors.New("backup archive entries differ from snapshot")
		}
		seen[header.Name] = true
		hash := sha256.New()
		if _, err := io.Copy(hash, reader); err != nil {
			return err
		}
		if header.Typeflag == tar.TypeReg && string(hash.Sum(nil)) != string(entry.digest[:]) {
			return errors.New("backup archive content differs from snapshot")
		}
	}
	if len(seen) != len(expected) {
		return errors.New("backup archive is incomplete")
	}
	// Reading to EOF verifies the gzip checksum and trailer.
	_, err = io.Copy(io.Discard, compressed)
	return err
}

func backupPrinterConfigs(target, backups *os.Root, previous string, now time.Time) error {
	return backupConfigTree(target, backups, previous, "config", now)
}

func backupConfigTree(target, backups *os.Root, previous, prefix string, now time.Time) error {
	return backupConfigTreeSelected(target, backups, previous, prefix, now, nil)
}

func backupConfigTreeSelected(target, backups *os.Root, previous, prefix string, now time.Time, include func(string) bool) error {
	info, err := backups.Stat(".")
	if err != nil {
		return err
	}
	owner := info.Sys().(*syscall.Stat_t)
	if !safeBackupDirectory(info) {
		return errors.New("config backups directory must be owner-writable or protected by the sticky bit")
	}
	temp := ".k2-backup-" + rand.Text()
	file, err := backups.OpenFile(temp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer backups.Remove(temp)
	compressed := gzip.NewWriter(file)
	writer := tar.NewWriter(compressed)
	contents := make(map[string]archiveEntry)
	files, treeErr := archiveTree(target, prefix, writer, contents, include)
	if err := errors.Join(treeErr, writer.Close(), compressed.Close(), file.Sync(), file.Close()); err != nil {
		return err
	}
	// Freshly provisioned directory trees may already contain empty directories.
	if files == 0 && previous == "" {
		return nil
	}
	if err := verifyBackup(backups, temp, contents); err != nil {
		return err
	}
	if err := prepareVerifiedBackup(backups, temp, int(owner.Gid)); err != nil {
		return err
	}
	if previous == "" {
		previous = "unrecorded"
	}
	name := fmt.Sprintf("k2-unlocked-before-update-%s-%s-%s.tar.gz", previous,
		now.UTC().Format("2006-01-02_15-04-05-UTC"), rand.Text())
	if err := backups.Link(temp, name); err != nil {
		return err
	}
	dir, err := backups.Open(".")
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

// Give the config group read access only after the complete archive is verified.
func prepareVerifiedBackup(backups *os.Root, name string, group int) error {
	file, err := backups.OpenFile(name, os.O_RDWR|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	return errors.Join(file.Chown(-1, group), file.Chmod(0640), file.Sync(), file.Close())
}
