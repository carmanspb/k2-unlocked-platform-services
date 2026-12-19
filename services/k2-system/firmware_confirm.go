package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/bootfile"
	"github.com/carmanspb/k2-unlocked-platform-services/internal/command"
	"github.com/carmanspb/k2-unlocked-platform-services/internal/udisk"
)

type trialReceipt struct {
	Slot     string `json:"slot"`
	Default  string `json:"default"`
	Kernel   string `json:"kernel"`
	Assembly string `json:"assembly"`
}

func (r trialReceipt) matches(args, assembly, kernel string) bool {
	if !firmwareHash.MatchString(assembly) || r.Assembly != assembly || r.Kernel != kernel {
		return false
	}
	roots := map[string]string{"A": "root=/dev/mmcblk0p6", "B": "root=/dev/mmcblk0p7"}
	fallback := map[string]string{"A": "B", "B": "A"}[r.Slot]
	if fallback == "" || roots[r.Default] == "" {
		return false
	}
	var root, origin []string
	for _, word := range strings.Fields(args) {
		if strings.HasPrefix(word, "root=") {
			root = append(root, word)
		}
		if strings.HasPrefix(word, "k2_dev_origin=") {
			origin = append(origin, word)
		}
	}
	return len(root) == 1 && root[0] == roots[r.Slot] && len(origin) == 1 && origin[0] == "k2_dev_origin="+fallback
}

func trialFrom(dir *os.Root, etc string) (trialReceipt, error) {
	var trial, verified trialReceipt
	read := func(name string, r *trialReceipt) error {
		b, err := bootfile.Read(dir, name, 16384, true)
		if err != nil {
			return err
		}
		return json.Unmarshal(b, r)
	}
	if err := read("pending.json", &trial); err != nil {
		return trial, err
	}
	if err := read("verified.json", &verified); err != nil {
		return trial, err
	}
	args, e1 := os.ReadFile("/proc/cmdline")
	assembly, e2 := os.ReadFile(filepath.Join(etc, "k2-unlocked/assembly-inputs.sha256"))
	kernel, e3 := os.ReadFile("/proc/sys/kernel/osrelease")
	if e1 != nil || e2 != nil || e3 != nil || verified.Assembly != trial.Assembly ||
		!trial.matches(string(args), strings.TrimSpace(string(assembly)), strings.TrimSpace(string(kernel))) {
		return trial, invalidFirmware
	}
	return trial, nil
}

func (p *platform) trialHealthy(ctx context.Context, root *os.Root) bool {
	if _, err := root.Lstat(".k2-unlocked-minimal-trial/boot-intent.json"); !errors.Is(err, os.ErrNotExist) {
		return false
	}
	status, err := p.printer(ctx)
	if err != nil || !klipperReady(status) || !status.Status.Motor.Ready {
		return false
	}
	for _, name := range []string{"k2-klipper", "k2-moonraker", "k2-touchscreen-backend", "k2-touchscreen"} {
		if !rc(name, "status") {
			return false
		}
	}
	return true
}

func (p *platform) confirmFirmware(ctx context.Context) {
	root, err := udisk.Open(p.mount, p.device)
	for i := 0; err != nil && i < 20; i++ {
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
		root, err = udisk.Open(p.mount, p.device)
	}
	if err != nil {
		return
	}
	defer root.Close()
	if _, err = root.Lstat(retiredFolder); err == nil {
		lock, err := p.packageLock()
		if err != nil {
			return
		}
		err = cleanRetired(root)
		lock.Close()
		if err != nil {
			return
		}
	}
	dir, err := bootfile.OpenDir(root, firmwareFolder)
	if err != nil {
		return
	}
	defer dir.Close()
	if _, err = dir.Lstat("pending.json"); err != nil {
		return
	}
	lock, err := p.packageLock()
	if err != nil {
		return
	}
	defer lock.Close()
	staged, err := p.stagedFirmware(root)
	if err != nil || staged.ID == "" {
		return
	}
	p.firmware.set(staged.ID, "confirming")
	defer func() {
		if p.firmware.active() {
			p.firmware.set(staged.ID, "failed")
		}
	}()
	trial, err := trialFrom(dir, p.etc)
	if err != nil {
		return
	}
	wait, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	for !p.trialHealthy(wait, root) {
		select {
		case <-wait.Done():
			return
		case <-time.After(3 * time.Second):
		}
	}
	if !p.finishTrial(wait, trial, dir) {
		return
	}
	if err = retireFirmware(root, dir, staged.ID); err != nil {
		return
	}
	p.firmware.set(staged.ID, "complete")
}
func (p *platform) finishTrial(wait context.Context, trial trialReceipt, dir *os.Root) bool {
	if data, err := bootfile.Read(dir, "automatic-packages", 3, true); err == nil {
		if string(data) != "on\n" {
			return false
		}
		etc, e := os.OpenRoot(filepath.Join(p.etc, "k2-unlocked"))
		if e != nil {
			return false
		}
		defer etc.Close()
		if bootfile.Publish(etc, "automatic-packages", data, 0600, true) != nil {
			return false
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return false
	}
	const tool = "/usr/libexec/k2-unlocked/boot-selection"
	current, err := command.Run(wait, 1024, tool, "default")
	if err != nil {
		return false
	}
	promote, ok := trial.promotion(strings.TrimSpace(string(current)))
	if ok && promote {
		_, err = command.Run(wait, 1024, tool, "promote", trial.Slot)
	}
	return ok && err == nil
}

// A restart may observe the paired selectors already restored.
func (r trialReceipt) promotion(current string) (needed, valid bool) {
	fallback := map[string]string{"A": "B", "B": "A"}[r.Slot]
	if fallback == "" || (r.Default != fallback && r.Default != r.Slot) {
		return false, false
	}
	if current == r.Default {
		return false, true
	}
	return current == fallback, current == fallback
}

const retiredFolder = firmwareFolder + ".retired"

// Leave the signed stage intact until its backup is safe. Renaming the
// directory commits confirmation before any receipts are removed.
func retireFirmware(root, dir *os.Root, id string) error {
	const source = "previous-writable.ext4"
	backup := ".k2-previous-" + id + ".ext4"
	src, srcErr := dir.Lstat(source)
	dst, dstErr := root.Lstat(backup)
	switch {
	case srcErr == nil && src.Mode().IsRegular() && errors.Is(dstErr, os.ErrNotExist):
		if err := root.Rename(firmwareFolder+"/"+source, backup); err != nil {
			return err
		}
	case errors.Is(srcErr, os.ErrNotExist) && dstErr == nil && dst.Mode().IsRegular():
		// The previous invocation already moved the backup.
	default:
		return invalidFirmware
	}
	if err := root.Rename(firmwareFolder, retiredFolder); err != nil {
		return err
	}
	return cleanRetired(root)
}

func cleanRetired(root *os.Root) error {
	dir, err := bootfile.OpenDir(root, retiredFolder)
	if err != nil {
		return err
	}
	defer dir.Close()
	for _, name := range []string{"automatic-packages", "rootfs.ext4", "boot.img", "firmware.zip", "installer.cpio.gz", "latest.json.sig", "latest.json", "verified.json", "pending.json"} {
		if err := dir.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return root.Remove(retiredFolder)
}
