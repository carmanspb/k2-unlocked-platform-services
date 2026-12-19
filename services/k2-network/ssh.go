package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/bootfile"
	"github.com/carmanspb/k2-unlocked-platform-services/internal/udisk"
)

const sshStorage = ".k2-unlocked/system/platform/private"
const hostKey = "dropbear_ed25519_host_key"
const hashFile = "root-password.sha512"

var validHash = regexp.MustCompile(`^\$6\$(rounds=[0-9]{4,9}\$)?[./A-Za-z0-9]{1,16}\$[./A-Za-z0-9]{86}$`)

func dropbearKey(args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/dropbearkey", args...)
	cmd.WaitDelay = time.Second
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("dropbearkey failed: %w", err)
	}
	return nil
}

func seedPasswordHash(secrets *os.Root, bundled string) error {
	image, err := os.OpenRoot(filepath.Dir(bundled))
	if err != nil {
		return fmt.Errorf("open packaged password directory %s: %w", filepath.Dir(bundled), err)
	}
	defer image.Close()
	saved, err := bootfile.Read(image, filepath.Base(bundled), 256, false)
	if err != nil {
		return fmt.Errorf("read packaged password hash %s: %w", bundled, err)
	}
	if !validHash.MatchString(strings.TrimSuffix(string(saved), "\n")) {
		return errors.New("invalid packaged root password hash")
	}
	if err := bootfile.Publish(secrets, hashFile, saved, 0600, false); err != nil && !errors.Is(err, os.ErrExist) {
		return fmt.Errorf("save persistent password hash: %w", err)
	}
	return nil
}

func loadHash(secrets *os.Root, seed func() error) (string, error) {
	saved, err := readOrSeedCredential(
		func() ([]byte, error) { return bootfile.Read(secrets, hashFile, 256, true) },
		seed,
	)
	if err != nil {
		return "", fmt.Errorf("prepare persistent password hash: %w", err)
	}
	hash := strings.TrimSuffix(string(saved), "\n")
	if !validHash.MatchString(hash) {
		return "", errors.New("invalid persistent root password hash")
	}
	return hash, nil
}

func shadowFor(data []byte, hash string) ([]byte, error) {
	lines := strings.Split(string(data), "\n")
	found := false
	for i, line := range lines {
		fields := strings.Split(line, ":")
		if fields[0] != "root" {
			continue
		}
		if found || len(fields) != 9 {
			return nil, errors.New("invalid root entry in /etc/shadow")
		}
		found = true
		fields[1] = hash
		lines[i] = strings.Join(fields, ":")
	}
	if !found {
		return nil, errors.New("missing root entry in /etc/shadow")
	}
	return []byte(strings.Join(lines, "\n")), nil
}

func seedHostKey(secrets *os.Root, runtimePath string) error {
	temp, err := os.MkdirTemp(runtimePath, ".key-")
	if err != nil {
		return fmt.Errorf("create temporary host-key directory in %s: %w", runtimePath, err)
	}
	defer os.RemoveAll(temp)
	if err := dropbearKey("-t", "ed25519", "-f", filepath.Join(temp, hostKey)); err != nil {
		return err
	}
	tempRoot, err := os.OpenRoot(temp)
	if err != nil {
		return fmt.Errorf("open temporary host-key directory: %w", err)
	}
	defer tempRoot.Close()
	key, err := bootfile.Read(tempRoot, hostKey, 8192, true)
	if err != nil {
		return fmt.Errorf("read generated host key: %w", err)
	}
	if err := bootfile.Publish(secrets, hostKey, key, 0600, false); err != nil && !errors.Is(err, os.ErrExist) {
		return fmt.Errorf("save persistent SSH host key: %w", err)
	}
	return nil
}

func readOrSeedCredential(read func() ([]byte, error), seed func() error) ([]byte, error) {
	data, err := read()
	if seed == nil || !errors.Is(err, os.ErrNotExist) {
		return data, err
	}
	if err := seed(); err != nil {
		return nil, err
	}
	return read()
}

// Only normal boot supplies callbacks to create missing credentials.
type sshSeeds struct {
	key, hash func() error
}

func prepareSSH(secrets, runtime *os.Root, runtimePath string, seeds sshSeeds) error {
	info, err := secrets.Stat(".")
	if err != nil {
		return err
	}
	if info.Mode().Perm() != 0700 || info.Sys().(*syscall.Stat_t).Uid != 0 {
		return errors.New("SSH storage must be a root-owned private directory")
	}
	if err := runtime.Mkdir("ssh", 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return fmt.Errorf("create runtime SSH directory %s: %w", runtimePath, err)
	}
	ssh, err := bootfile.OpenDir(runtime, "ssh")
	if err != nil {
		return fmt.Errorf("open runtime SSH directory %s: %w", runtimePath, err)
	}
	defer ssh.Close()
	info, err = ssh.Stat(".")
	if err != nil {
		return err
	}
	if info.Mode().Perm() != 0700 || info.Sys().(*syscall.Stat_t).Uid != 0 {
		return errors.New("SSH runtime directory must be private")
	}
	key, err := readOrSeedCredential(
		func() ([]byte, error) { return bootfile.Read(secrets, hostKey, 8192, true) },
		seeds.key,
	)
	if err != nil {
		return fmt.Errorf("prepare persistent SSH host key: %w", err)
	}
	if !bytes.HasPrefix(key, []byte("\x00\x00\x00\x0bssh-ed25519")) {
		return errors.New("invalid persistent Ed25519 host key")
	}
	if err := bootfile.Publish(ssh, hostKey, key, 0600, true); err != nil {
		return fmt.Errorf("publish runtime host key %s: %w", filepath.Join(runtimePath, hostKey), err)
	}
	if err := dropbearKey("-y", "-f", filepath.Join(runtimePath, hostKey)); err != nil {
		return fmt.Errorf("check runtime host key: %w", err)
	}
	hash, err := loadHash(secrets, seeds.hash)
	if err != nil {
		return err
	}
	return installShadow(ssh, runtimePath, hash)
}

func installShadow(ssh *os.Root, runtimePath, hash string) error {
	etc, err := os.OpenRoot("/etc")
	if err != nil {
		return err
	}
	defer etc.Close()
	data, err := bootfile.Read(etc, "shadow", 64<<10, false)
	if err != nil {
		return fmt.Errorf("read /etc/shadow: %w", err)
	}
	shadow, err := shadowFor(data, hash)
	if err != nil {
		return err
	}
	target := filepath.Join(runtimePath, "shadow")
	old, err := os.Stat(target)
	if err == nil {
		current, err := os.Stat("/etc/shadow")
		if err != nil {
			return err
		}
		if os.SameFile(old, current) {
			if err := syscall.Unmount("/etc/shadow", 0); err != nil {
				return err
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := bootfile.Publish(ssh, "shadow", shadow, 0600, true); err != nil {
		return fmt.Errorf("write runtime shadow %s: %w", target, err)
	}
	if err := syscall.Mount(target, "/etc/shadow", "", syscall.MS_BIND, ""); err != nil {
		return fmt.Errorf("bind runtime shadow onto /etc/shadow: %w", err)
	}
	if err := syscall.Mount("", "/etc/shadow", "", syscall.MS_REMOUNT|syscall.MS_BIND|syscall.MS_RDONLY, ""); err != nil {
		return errors.Join(fmt.Errorf("make /etc/shadow bind mount read-only: %w", err), syscall.Unmount("/etc/shadow", 0))
	}
	return nil
}

func prepareStoredSSH(storage, runtime *os.Root, bundled, runtimePath string, report bool) error {
	secrets, err := bootfile.OpenDir(storage, sshStorage)
	if err != nil {
		return fmt.Errorf("open SSH storage directory %s: %w", sshStorage, err)
	}
	defer secrets.Close()
	sshPath := filepath.Join(runtimePath, "ssh")
	result := prepareSSH(secrets, runtime, sshPath, sshSeeds{
		key:  func() error { return seedHostKey(secrets, sshPath) },
		hash: func() error { return seedPasswordHash(secrets, bundled) },
	})
	if report {
		info, err := secrets.Stat(".")
		if err == nil && info.Mode().Perm() == 0700 && info.Sys().(*syscall.Stat_t).Uid == 0 {
			message := "SSH credentials prepared"
			if result != nil {
				message = "SSH preparation failed: " + result.Error()
			}
			if err := bootfile.Publish(secrets, "ssh-startup.txt", []byte(message+"\n"), 0600, true); err != nil {
				return errors.Join(result, fmt.Errorf("save SSH startup report: %w", err))
			}
		}
	}
	return result
}

func runSSH(mount, device, bundled, runtimePath string, report bool) error {
	storage, err := udisk.Open(mount, device)
	if err != nil {
		return fmt.Errorf("verify UDISK for SSH: %w", err)
	}
	defer storage.Close()
	if err := os.MkdirAll(runtimePath, 0755); err != nil {
		return fmt.Errorf("create SSH runtime root: %w", err)
	}
	runtime, err := os.OpenRoot(runtimePath)
	if err != nil {
		return fmt.Errorf("open SSH runtime root: %w", err)
	}
	defer runtime.Close()
	return prepareStoredSSH(storage, runtime, bundled, runtimePath, report)
}
