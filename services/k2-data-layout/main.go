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
	"strings"
	"syscall"
	"time"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/bootfile"
	"github.com/carmanspb/k2-unlocked-platform-services/internal/udisk"
)

const managedRoot = ".k2-unlocked"
const defaultLayout = "/etc/k2-unlocked/data-layout.json"
const webParent = ".k2-unlocked/system/platform"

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
	return repairDirectoryMetadata(root, directory, uid, gid)
}

func repairDirectoryMetadata(root *os.Root, directory directory, uid, gid int) error {
	handle, err := root.OpenFile(directory.name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_DIRECTORY, 0)
	if err != nil {
		return err
	}
	defer handle.Close()
	info, err := handle.Stat()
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

func selectWeb(root, runtime *os.Root) error {
	const persistent = "web-current"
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
	layoutPath := flag.String("layout", defaultLayout, "data layout JSON")
	var applications []string
	flag.Func("applications", "comma-separated application tags to include (default all)", func(value string) error {
		applications = []string{}
		if value != "" {
			applications = strings.Split(value, ",")
		}
		return nil
	})
	flag.Parse()
	if *attempts < 1 || *attempts > 60 || *interval < 0 || *interval > time.Second*10 || *uid < 0 || *gid < 0 {
		return errors.New("invalid mount retry or ownership settings")
	}
	plan, err := loadLayout(*layoutPath, applications)
	if err != nil {
		return fmt.Errorf("load data layout: %w", err)
	}
	if *web {
		if err := plan.verifyWebLayout(); err != nil {
			return err
		}
	}
	for attempt := 1; ; attempt++ {
		root, err := udisk.Open(*mount, *device)
		if err == nil {
			defer root.Close()
			if err := repair(root, *mount, *uid, *gid, plan); err != nil {
				return err
			}
			if err := restoreTools(root); err != nil {
				log.Printf("Restore firmware tools: %v", err)
			}
			if err := importRadio(root); err != nil {
				log.Printf("Wi-Fi radio storage import: %v", err)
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
			webRoot, err := bootfile.OpenDir(root, webParent)
			if err != nil {
				return err
			}
			defer webRoot.Close()
			return selectWeb(webRoot, runtimeRoot)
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
