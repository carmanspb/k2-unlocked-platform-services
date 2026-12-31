package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/bootfile"
)

const firmwareAttemptFile = firmwareChannelDir + "/firmware-attempt.json"
const firmwareAttemptLimit = 384 << 10

var attemptToken = regexp.MustCompile(`^[A-Z2-7]{26}$`)

// One private status receipt survives stage retirement. The exact signed
// offer identifies the attempted release without requiring a network lookup.
type firmwareAttempt struct {
	Token     string `json:"attempt"`
	Phase     string `json:"phase"`
	Reason    string `json:"reason,omitempty"`
	Assembly  string `json:"assembly,omitempty"`
	Metadata  []byte `json:"metadata"`
	Signature []byte `json:"signature"`
}

func newFirmwareAttempt(v verifiedFirmware) firmwareAttempt {
	return firmwareAttempt{Token: rand.Text(), Phase: "handoff", Metadata: v.raw, Signature: v.sig}
}

func (a firmwareAttempt) id() string {
	return fmt.Sprintf("%x", sha256.Sum256(a.Metadata))
}

func (a firmwareAttempt) progress(r firmwareRelease, stage, reason string) firmwareProgress {
	return firmwareProgress{ID: a.id(), Stage: stage, Attempt: a.Token, Target: r.Version, Reason: reason}
}

func decodeFirmwareAttempt(data, key []byte) (firmwareAttempt, firmwareRelease, error) {
	var a firmwareAttempt
	var r firmwareRelease
	if json.Unmarshal(data, &a) != nil || !attemptToken.MatchString(a.Token) ||
		len(a.Metadata) == 0 || len(a.Metadata) > 256<<10 || len(a.Signature) == 0 || len(a.Signature) > 1024 {
		return a, r, invalidFirmware
	}
	switch a.Phase {
	case "handoff":
		if a.Reason != "" || a.Assembly != "" {
			return a, r, invalidFirmware
		}
	case "failed":
		if !validFirmwareFailure(a.Reason) || a.Assembly != "" {
			return a, r, invalidFirmware
		}
	case "confirmed":
		if a.Reason != "" || !firmwareHash.MatchString(a.Assembly) {
			return a, r, invalidFirmware
		}
	default:
		return a, r, invalidFirmware
	}
	r, err := verifyFirmware(a.Metadata, a.Signature, key)
	if err != nil || !validAttemptRelease(r) {
		return a, r, invalidFirmware
	}
	return a, r, nil
}

func validAttemptRelease(r firmwareRelease) bool {
	return firmwareVersion.MatchString(r.Version) && !strings.HasPrefix(r.Version, "v") &&
		platformRelease.MatchString(r.Platform) && kernelRelease.MatchString(r.Kernel) &&
		firmwareHash.MatchString(r.Firmware) && firmwareHash.MatchString(r.Installer) &&
		(r.Alpine == nil || alpineRelease.MatchString(*r.Alpine))
}

func validFirmwareFailure(reason string) bool {
	switch reason {
	case "handoff-failed", "handoff-interrupted", "trial-identity", "trial-health", "confirmation", "status-unavailable":
		return true
	}
	return false
}

func (p *platform) readFirmwareAttemptFile(root *os.Root) ([]byte, error) {
	if p.firmwareAttemptReader != nil {
		return p.firmwareAttemptReader(root)
	}
	dir, err := bootfile.OpenDir(root, firmwareChannelDir)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	return bootfile.Read(dir, "firmware-attempt.json", firmwareAttemptLimit, true)
}

func (p *platform) readFirmwareAttempt(root *os.Root) (firmwareAttempt, firmwareRelease, error) {
	data, err := p.readFirmwareAttemptFile(root)
	if err != nil {
		return firmwareAttempt{}, firmwareRelease{}, err
	}
	key, err := os.ReadFile(filepath.Join(p.etc, "apk/keys/k2-unlocked.rsa.pub"))
	if err != nil {
		return firmwareAttempt{}, firmwareRelease{}, err
	}
	return decodeFirmwareAttempt(data, key)
}

func saveFirmwareAttempt(root *os.Root, a firmwareAttempt) error {
	data, err := json.Marshal(a)
	if err != nil || len(data) > firmwareAttemptLimit {
		return invalidFirmware
	}
	return bootfile.Publish(root, firmwareAttemptFile, data, 0600, true)
}

// Called under the existing package lock when accepting a new ordinary
// download/install. Do not remove unknown or non-private files.
func (p *platform) clearFirmwareAttempt(root *os.Root) error {
	dir, err := bootfile.OpenDir(root, firmwareChannelDir)
	if err != nil {
		return err
	}
	defer dir.Close()
	const name = "firmware-attempt.json"
	if _, err = p.readFirmwareAttemptFile(root); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err = dir.Remove(name); err != nil {
		return err
	}
	handle, err := dir.Open(".")
	if err != nil {
		return err
	}
	defer handle.Close()
	return handle.Sync()
}

type runningFirmware struct {
	Version, Platform, Kernel, Alpine, Assembly string
}

func (r runningFirmware) matches(target firmwareRelease) bool {
	return r.Version == target.Version && r.Platform == target.Platform && r.Kernel == target.Kernel &&
		(target.Alpine == nil || r.Alpine == *target.Alpine) && firmwareHash.MatchString(r.Assembly)
}

func (p *platform) installedFirmware() (runningFirmware, error) {
	if p.firmwareIdentityReader != nil {
		return p.firmwareIdentityReader()
	}
	var r runningFirmware
	read := func(path string) (string, error) {
		data, err := os.ReadFile(path)
		return strings.TrimSpace(string(data)), err
	}
	var err error
	if r.Version, err = read(filepath.Join(p.etc, "k2-unlocked/firmware-version")); err != nil {
		return r, err
	}
	if r.Assembly, err = read(filepath.Join(p.etc, "k2-unlocked/assembly-inputs.sha256")); err != nil {
		return r, err
	}
	release, err := read(filepath.Join(filepath.Dir(p.etc), "usr/lib/os-release"))
	if err != nil {
		return r, err
	}
	for _, line := range strings.Split(release, "\n") {
		if v, ok := strings.CutPrefix(line, "K2_PLATFORM_VERSION="); ok {
			r.Platform = strings.Trim(v, "\"")
		}
	}
	if r.Kernel, err = read("/proc/sys/kernel/osrelease"); err != nil {
		return r, err
	}
	r.Alpine, _ = read(filepath.Join(p.etc, "alpine-release"))
	return r, nil
}

func (p *platform) recoveredFirmwareProgress(root *os.Root) (firmwareProgress, bool) {
	a, r, err := p.readFirmwareAttempt(root)
	if errors.Is(err, os.ErrNotExist) {
		return firmwareProgress{}, false
	}
	if err != nil {
		return firmwareProgress{Stage: "failed", Reason: "status-unavailable"}, true
	}
	switch a.Phase {
	case "failed":
		return a.progress(r, "failed", a.Reason), true
	case "confirmed":
		running, err := p.installedFirmware()
		if err != nil || !running.matches(r) || running.Assembly != a.Assembly {
			return a.progress(r, "failed", "trial-identity"), true
		}
		for _, name := range []string{firmwareFolder, retiredFolder} {
			if _, err = root.Lstat(name); !errors.Is(err, os.ErrNotExist) {
				return a.progress(r, "failed", "cleanup"), true
			}
		}
		return a.progress(r, "complete", ""), true
	}
	if _, err = root.Lstat(firmwareFolder + "/pending.json"); err == nil {
		return a.progress(r, "confirming", ""), true
	}
	return a.progress(r, "failed", p.interruptedFirmwareReason(r)), true
}

// An older target may have completed its original confirmation without
// knowing this receipt. The running version alone does not prove that.
func (p *platform) interruptedFirmwareReason(r firmwareRelease) string {
	running, err := p.installedFirmware()
	if err == nil && running.matches(r) {
		return "status-unavailable"
	}
	return "handoff-interrupted"
}

func (p *platform) failFirmwareAttempt(root *os.Root, a firmwareAttempt, r firmwareRelease, reason string) {
	a.Phase, a.Reason, a.Assembly = "failed", reason, ""
	// Even if storage fails, the live status remains a clear failure.
	_ = saveFirmwareAttempt(root, a)
	p.firmware.setProgress(a.progress(r, "failed", reason))
}
