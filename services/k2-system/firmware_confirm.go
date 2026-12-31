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
	root, err := p.openFirmwarePreference()
	for i := 0; err != nil && i < 20; i++ {
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
		root, err = p.openFirmwarePreference()
	}
	if err != nil {
		return
	}
	defer root.Close()
	lock, err := p.packageLock()
	if err != nil {
		return
	}
	defer lock.Close()
	if _, err = root.Lstat(retiredFolder); err == nil {
		if err = cleanRetired(root); err != nil {
			return
		}
	}
	dir, err := bootfile.OpenDir(root, firmwareFolder)
	if errors.Is(err, os.ErrNotExist) {
		p.recordInterruptedFirmware(root)
		return
	}
	if err != nil {
		return
	}
	defer dir.Close()
	if _, err = dir.Lstat("pending.json"); errors.Is(err, os.ErrNotExist) {
		p.recordInterruptedFirmware(root)
		return
	}
	if err != nil {
		return
	}
	p.confirmPendingFirmware(ctx, root, dir, firmwareConfirmOps{
		trial:   func(dir *os.Root) (trialReceipt, error) { return trialFrom(dir, p.etc) },
		healthy: p.trialHealthy, finish: p.finishTrial,
	})
}

func (p *platform) recordInterruptedFirmware(root *os.Root) {
	a, r, err := p.readFirmwareAttempt(root)
	if err == nil && a.Phase == "handoff" {
		p.failFirmwareAttempt(root, a, r, p.interruptedFirmwareReason(r))
	}
}

type firmwareConfirmOps struct {
	trial   func(*os.Root) (trialReceipt, error)
	healthy func(context.Context, *os.Root) bool
	finish  func(context.Context, trialReceipt, *os.Root) bool
}

func (p *platform) confirmPendingFirmware(ctx context.Context, root, dir *os.Root, ops firmwareConfirmOps) {
	v, err := p.readStagedFirmware(root)
	if err != nil || v.offer == nil {
		p.firmware.setProgress(firmwareProgress{Stage: "failed", Reason: "status-unavailable"})
		return
	}
	a, _, err := p.readFirmwareAttempt(root)
	// The status receipt is not the authority to promote a boot. Older
	// sources may lack it, or a previous attempt may have left it behind.
	canRecord := err == nil || errors.Is(err, os.ErrNotExist)
	if err != nil || a.id() != firmwareMetadataID(v.raw) {
		a = newFirmwareAttempt(v)
	}
	r := v.release
	if !validAttemptRelease(r) {
		p.firmware.setProgress(firmwareProgress{ID: firmwareMetadataID(v.raw), Stage: "failed", Reason: "status-unavailable"})
		return
	}
	fail := func(reason string) {
		if canRecord {
			p.failFirmwareAttempt(root, a, r, reason)
		} else {
			p.firmware.setProgress(a.progress(r, "failed", reason))
		}
	}
	p.firmware.setProgress(a.progress(r, "confirming", ""))
	trial, err := ops.trial(dir)
	running, identityErr := p.installedFirmware()
	if a.Phase == "confirmed" {
		if identityErr != nil || !running.matches(r) || running.Assembly != a.Assembly {
			p.firmware.setProgress(a.progress(r, "failed", "trial-identity"))
			return
		}
		if err != nil || running.Assembly != trial.Assembly {
			p.firmware.setProgress(a.progress(r, "failed", "cleanup"))
			return
		}
	} else if err != nil || identityErr != nil || !running.matches(r) || running.Assembly != trial.Assembly {
		fail("trial-identity")
		return
	}
	wait, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	for !ops.healthy(wait, root) {
		select {
		case <-wait.Done():
			fail("trial-health")
			return
		case <-time.After(3 * time.Second):
		}
	}
	if a.Phase != "confirmed" && !ops.finish(wait, trial, dir) {
		fail("confirmation")
		return
	}
	// The target has been positively confirmed, including boot selection.
	// Persist before retiring signed stage data; a later status read validates
	// the exact running target again and refuses success until cleanup finishes.
	a.Phase, a.Reason, a.Assembly = "confirmed", "", trial.Assembly
	saved := canRecord && saveFirmwareAttempt(root, a) == nil
	if err = retireFirmware(root, dir, a.id()); err != nil {
		p.firmware.setProgress(a.progress(r, "failed", "cleanup"))
		return
	}
	reason := ""
	if !saved {
		reason = "status-unavailable"
	}
	p.firmware.setProgress(a.progress(r, "complete", reason))
}

// The handoff has always recorded on explicitly and represented off by an
// absent marker. Preserve that ABI for both older sources and older targets.
func handoffAutomaticPackages(data []byte, err error) ([]byte, error) {
	if errors.Is(err, os.ErrNotExist) {
		return []byte("off\n"), nil
	}
	if err != nil || string(data) != "on\n" {
		return nil, invalidFirmware
	}
	return data, nil
}

func (p *platform) restoreAutomaticPackages(dir *os.Root) error {
	data, err := handoffAutomaticPackages(bootfile.Read(dir, "automatic-packages", 3, true))
	if err != nil {
		return err
	}
	etc, err := os.OpenRoot(filepath.Join(p.etc, "k2-unlocked"))
	if err != nil {
		return err
	}
	defer etc.Close()
	// The target image defaults on for a fresh installation. A firmware
	// upgrade must replace that default with the source's actual setting.
	return bootfile.Publish(etc, "automatic-packages", data, 0600, true)
}

func (p *platform) finishTrial(wait context.Context, trial trialReceipt, dir *os.Root) bool {
	if p.restoreAutomaticPackages(dir) != nil {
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

// Older RAM installers left a writable image in the stage. Preserve it
// when present, but new installs and retries need only the signed stage.
func retireFirmware(root, dir *os.Root, id string) error {
	const source = "previous-writable.ext4"
	if src, err := dir.Lstat(source); err == nil {
		backup := ".k2-previous-" + id + ".ext4"
		if _, err := root.Lstat(backup); !src.Mode().IsRegular() || !errors.Is(err, os.ErrNotExist) {
			return invalidFirmware
		}
		if err := root.Rename(firmwareFolder+"/"+source, backup); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	// Commit confirmation before removing any receipts.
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
