package main

import (
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/udisk"
)

const managedRoot = ".k2-unlocked"

type directory struct {
	name string
	mode fs.FileMode
}

func preserve(root *os.Root, path string) error {
	backup := path + ".k2-preserved-" + rand.Text()
	if err := root.Rename(path, backup); err != nil {
		return fmt.Errorf("preserve %s: %w", path, err)
	}
	log.Printf("preserved conflicting managed path %s at %s", path, backup)
	return nil
}

func ensureDirectory(root *os.Root, directory directory, uid, gid int) error {
	info, err := root.Lstat(directory.name)
	if err == nil && !info.IsDir() {
		if err := preserve(root, directory.name); err != nil {
			return err
		}
		err = fs.ErrNotExist
	}
	if errors.Is(err, fs.ErrNotExist) {
		err = root.Mkdir(directory.name, directory.mode.Perm())
	}
	if err != nil {
		return err
	}
	handle, err := root.OpenFile(directory.name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_DIRECTORY, 0)
	if err != nil {
		return err
	}
	defer handle.Close()
	info, err = handle.Stat()
	if err != nil {
		return err
	}
	owner := info.Sys().(*syscall.Stat_t)
	if int(owner.Uid) != uid || int(owner.Gid) != gid {
		if err := handle.Chown(uid, gid); err != nil {
			return err
		}
		info, err = handle.Stat()
		if err != nil {
			return err
		}
	}
	if info.Mode()&(fs.ModePerm|fs.ModeSetuid|fs.ModeSetgid|fs.ModeSticky) != directory.mode {
		return handle.Chmod(directory.mode)
	}
	return nil
}

func setLink(root *os.Root, path, target string) error {
	info, err := root.Lstat(path)
	switch {
	case err == nil && info.Mode()&fs.ModeSymlink != 0:
		existing, err := root.Readlink(path)
		if err != nil || existing == target {
			return err
		}
	case err == nil:
		if err := preserve(root, path); err != nil {
			return err
		}
	case !errors.Is(err, fs.ErrNotExist):
		return err
	}
	temp := filepath.Join(filepath.Dir(path), ".k2-link-"+rand.Text())
	if err := root.Symlink(target, temp); err != nil {
		return err
	}
	defer root.Remove(temp)
	return root.Rename(temp, path)
}

var supportedApplications = []string{"klipper", "moonraker", "touchscreen", "camera", "creality-bridge"}

func repair(root *os.Root, mount string, uid, gid int, applications []string) error {
	for _, application := range applications {
		if !slices.Contains(supportedApplications, application) {
			return fmt.Errorf("unsupported application %q", application)
		}
	}
	dirs := []directory{
		{".k2-unlocked", 0755},
		{".k2-unlocked/printer_data", 0755},
		{".k2-unlocked/printer_data/config", 0770 | fs.ModeSetgid},
		{".k2-unlocked/printer_data/config/printer", 0770 | fs.ModeSetgid},
		{".k2-unlocked/printer_data/database", 0700},
		{".k2-unlocked/printer_data/logs", 0770 | fs.ModeSetgid},
		{".k2-unlocked/update", 0700},
		{".k2-unlocked/update/pending", 0700},
		{".k2-unlocked/system", 0755},
		{".k2-unlocked/system/platform", 0755},
		{".k2-unlocked/system/platform/network", 0700},
		{".k2-unlocked/system/platform/wifi", 0700},
		{".k2-unlocked/system/platform/private", 0700},
		{".k2-unlocked/system/creality-bridge-state", 0700},
	}
	for _, application := range applications {
		dirs = append(dirs, directory{filepath.Join(".k2-unlocked/printer_data/config/printer", application), 0770 | fs.ModeSetgid})
	}
	for _, dir := range dirs {
		if err := ensureDirectory(root, dir, uid, gid); err != nil {
			return fmt.Errorf("prepare %s: %w", dir.name, err)
		}
	}
	for _, name := range []string{"gcodes", "timelapse"} {
		path := filepath.Join("printer_data", name)
		for _, part := range []string{"printer_data", path} {
			if err := root.Mkdir(part, 0755); err != nil && !errors.Is(err, fs.ErrExist) {
				return err
			}
			info, err := root.Lstat(part)
			if err != nil {
				return err
			}
			if !info.IsDir() {
				return fmt.Errorf("shared directory %s is not a directory", part)
			}
		}
		if err := setLink(root, filepath.Join(managedRoot, path), filepath.Join(mount, path)); err != nil {
			return err
		}
	}
	return nil
}

func selectWeb(root, runtime *os.Root) error {
	const persistent = ".k2-unlocked/system/platform/web-current"
	target, err := root.Readlink(persistent)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if target != "/var/www/fluidd" && target != "/var/www/mainsail" {
		target = "/var/www/fluidd"
	}
	info, err := os.Stat(filepath.Join(target, "index.html"))
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not an installed web root", target)
	}
	if err := runtime.MkdirAll("web", 0755); err != nil {
		return err
	}
	if err := setLink(root, persistent, target); err != nil {
		return err
	}
	return setLink(runtime, "web/current", target)
}

func run() error {
	mount := flag.String("mount", udisk.Mount, "UDISK mount")
	device := flag.String("device", udisk.Device, "expected UDISK block device")
	runtime := flag.String("runtime", "/run/k2-unlocked", "runtime directory")
	web := flag.Bool("web", true, "select and expose the installed web root")
	uid := flag.Int("uid", 0, "owner of managed directories")
	gid := flag.Int("gid", 0, "group of managed directories")
	attempts := flag.Int("attempts", 10, "number of mount checks")
	interval := flag.Duration("interval", time.Second, "interval between mount checks")
	selected := flag.String("applications", strings.Join(supportedApplications, ","), "comma-separated applications whose config directories the build needs")
	flag.Parse()
	var applications []string
	if *selected != "" {
		applications = strings.Split(*selected, ",")
	}
	if *attempts < 1 || *attempts > 60 || *interval < 0 || *interval > time.Second*10 || *uid < 0 || *gid < 0 {
		return errors.New("invalid mount retry or ownership settings")
	}
	for attempt := 1; ; attempt++ {
		root, err := udisk.Open(*mount, *device)
		if err == nil {
			defer root.Close()
			if err := repair(root, *mount, *uid, *gid, applications); err != nil {
				return err
			}
			if !*web {
				return nil
			}
			if err := os.MkdirAll(*runtime, 0755); err != nil {
				return err
			}
			runtimeRoot, err := os.OpenRoot(*runtime)
			if err != nil {
				return err
			}
			defer runtimeRoot.Close()
			return selectWeb(root, runtimeRoot)
		}
		if attempt == *attempts {
			return fmt.Errorf("verify UDISK: %w", err)
		}
		time.Sleep(*interval)
	}
}

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}
