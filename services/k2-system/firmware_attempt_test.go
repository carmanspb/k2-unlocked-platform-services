package main

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/bootfile"
)

type attemptFixture struct {
	p         *platform
	root, dir *os.Root
	v         verifiedFirmware
	running   runningFirmware
}

func newAttemptFixture(t *testing.T) *attemptFixture {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	public, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	public = pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: public})
	root, dir := firmwareStageForRetirement(t)
	for _, name := range []string{"pending.json", "verified.json", "boot.img", "rootfs.ext4"} {
		if err = dir.Remove(name); err != nil {
			t.Fatal(err)
		}
	}
	if err = root.MkdirAll(firmwareChannelDir, 0700); err != nil {
		t.Fatal(err)
	}
	r := firmwareRelease{Version: "5.9.0-beta.1", Platform: "2.0.7-beta.1", Kernel: "6.18.66-k2unlocked-2.0.1",
		Firmware: strings.Repeat("a", 64), Installer: strings.Repeat("b", 64)}
	raw, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256(raw)
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, hash[:])
	if err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{"latest.json": raw, "latest.json.sig": sig} {
		if err = dir.WriteFile(name, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	etc := t.TempDir()
	if err = os.MkdirAll(filepath.Join(etc, "apk/keys"), 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(etc, "apk/keys/k2-unlocked.rsa.pub"), public, 0600); err != nil {
		t.Fatal(err)
	}
	f := &attemptFixture{root: root, dir: dir, running: runningFirmware{Version: "5.7.0-alpha.1", Platform: "2.0.7-alpha.1", Kernel: r.Kernel, Assembly: strings.Repeat("c", 64)}}
	f.v = verifiedFirmware{release: r, raw: raw, sig: sig}
	f.v.offer = &firmwareOffer{ID: newFirmwareAttempt(f.v).id(), Version: r.Version}
	f.p = &platform{etc: etc, runtime: t.TempDir(), firmwarePreferenceRoot: func() (*os.Root, error) { return root.OpenRoot(".") },
		firmwareIdentityReader: func() (runningFirmware, error) { return f.running, nil },
		firmwareAttemptReader: func(root *os.Root) ([]byte, error) {
			// Host CI is unprivileged; production also enforces root ownership.
			return bootfile.Read(root, firmwareAttemptFile, firmwareAttemptLimit, false)
		}}
	return f
}

func (f *attemptFixture) status(t *testing.T) firmwareProgress {
	t.Helper()
	methods := map[string]method{}
	f.p.register(methods)
	v, failure := methods["firmware.status"](t.Context(), nil)
	if failure != nil {
		t.Fatal(failure)
	}
	return v.(firmwareProgress)
}

func (f *attemptFixture) persist(t *testing.T) firmwareAttempt {
	t.Helper()
	a := newFirmwareAttempt(f.v)
	if err := saveFirmwareAttempt(f.root, a); err != nil {
		t.Fatal(err)
	}
	return a
}

func TestFirmwareAttemptInterruptedBeforePendingAndRetry(t *testing.T) {
	f := newAttemptFixture(t)
	if got := f.status(t); got.Stage != "staged" || got.Attempt != "" {
		t.Fatal(got)
	}
	a := f.persist(t)
	// Startup as on the old boot; there is no pending/verified receipt.
	f.p.confirmFirmware(t.Context())
	got := f.status(t)
	if got.Stage != "failed" || got.Reason != "handoff-interrupted" || got.Attempt != a.Token || got.Target != f.v.release.Version || got.Current != "5.7.0-alpha.1" {
		t.Fatal(got)
	}
	f.p.firmware.set("", "")
	if got = f.status(t); got.Stage != "failed" || got.Attempt != a.Token {
		t.Fatal(got)
	}
	if err := f.p.checkOrdinaryFirmwareStage(f.root); err != nil {
		t.Fatal(err)
	}
	if err := f.p.clearFirmwareAttempt(f.root); err != nil {
		t.Fatal(err)
	}
	if got = f.status(t); got.Stage != "staged" || got.Attempt != "" {
		t.Fatal(got)
	}
	next := f.persist(t)
	if next.Token == a.Token {
		t.Fatal("retry reused identity")
	}
}

func TestFirmwareConfirmationRequiresExactRunningRelease(t *testing.T) {
	f := newAttemptFixture(t)
	a := f.persist(t)
	for _, name := range []string{"pending.json", "verified.json"} {
		if err := f.dir.WriteFile(name, []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	trial := trialReceipt{Slot: "B", Default: "B", Kernel: f.v.release.Kernel, Assembly: strings.Repeat("d", 64)}
	calls := 0
	ops := firmwareConfirmOps{trial: func(*os.Root) (trialReceipt, error) { return trial, nil },
		healthy: func(context.Context, *os.Root) bool { return true },
		finish:  func(context.Context, trialReceipt, *os.Root) bool { calls++; return true }}
	f.p.confirmPendingFirmware(t.Context(), f.root, f.dir, ops)
	if got := f.status(t); got.Stage != "failed" || got.Reason != "trial-identity" || got.Attempt != a.Token || calls != 0 {
		t.Fatal(got, calls)
	}
	if _, err := f.dir.Lstat("pending.json"); err != nil {
		t.Fatal("lost recovery evidence", err)
	}
	f.running = runningFirmware{Version: f.v.release.Version, Platform: f.v.release.Platform, Kernel: f.v.release.Kernel, Assembly: trial.Assembly}
	f.p.confirmPendingFirmware(t.Context(), f.root, f.dir, ops)
	if got := f.status(t); got.Stage != "complete" || got.Attempt != a.Token || calls != 1 {
		t.Fatal(got, calls)
	}
	if _, err := f.root.Lstat(firmwareFolder); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("stage not retired", err)
	}
	f.p.firmware.set("", "")
	if got := f.status(t); got.Stage != "complete" || got.Attempt != a.Token {
		t.Fatal(got)
	}
	f.running.Version = "5.7.0-alpha.1"
	if got := f.status(t); got.Stage != "failed" || got.Reason != "trial-identity" {
		t.Fatal(got)
	}
}

func TestFirmwareAttemptRejectsTamperedSignature(t *testing.T) {
	f := newAttemptFixture(t)
	a := f.persist(t)
	a.Metadata[0] ^= 1
	if err := saveFirmwareAttempt(f.root, a); err != nil {
		t.Fatal(err)
	}
	if got := f.status(t); got.Stage != "failed" || got.Reason != "status-unavailable" {
		t.Fatal(got)
	}
}

func TestFirmwareOlderTargetWithoutReceiptCannotClaimConfirmation(t *testing.T) {
	f := newAttemptFixture(t)
	a := f.persist(t)
	f.running = runningFirmware{Version: f.v.release.Version, Platform: f.v.release.Platform,
		Kernel: f.v.release.Kernel, Assembly: strings.Repeat("d", 64)}
	// Older target confirmation retires the original stage normally, but it
	// cannot mark the new status record. A later reader must not claim success.
	if err := retireFirmware(f.root, f.dir, a.id()); err != nil {
		t.Fatal(err)
	}
	f.p.confirmFirmware(t.Context())
	if got := f.status(t); got.Stage != "failed" || got.Reason != "status-unavailable" || got.Attempt != a.Token {
		t.Fatal(got)
	}
	if _, err := f.root.Lstat(firmwareFolder); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}

func TestFirmwareAttemptPublishedOffer(t *testing.T) {
	dir := os.Getenv("K2_TEST_SIGNED_FIRMWARE_OFFER")
	if dir == "" {
		t.Skip("provide the exact public metadata, signature and public key")
	}
	f := newAttemptFixture(t)
	read := func(name string) []byte {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	raw, sig, key := read("latest.json"), read("latest.json.sig"), read("public.pem")
	release, err := verifyFirmware(raw, sig, key)
	if err != nil {
		t.Fatal(err)
	}
	f.v = verifiedFirmware{release: release, raw: raw, sig: sig}
	f.v.offer = &firmwareOffer{ID: newFirmwareAttempt(f.v).id(), Version: release.Version}
	if err = f.dir.WriteFile("latest.json", raw, 0600); err != nil {
		t.Fatal(err)
	}
	if err = f.dir.WriteFile("latest.json.sig", sig, 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(f.p.etc, "apk/keys/k2-unlocked.rsa.pub"), key, 0600); err != nil {
		t.Fatal(err)
	}
	f.p.firmwareAttemptReader = func(root *os.Root) ([]byte, error) {
		return bootfile.Read(root, firmwareAttemptFile, firmwareAttemptLimit, false)
	}
	f.persist(t)
	f.p.confirmFirmware(t.Context())
	got := f.status(t)
	if got.Stage != "failed" || got.Reason != "handoff-interrupted" || got.ID != f.v.offer.ID || got.Target != release.Version {
		t.Fatal(got)
	}
}

func TestFirmwareStatusReceiptCannotBlockVerifiedTrial(t *testing.T) {
	f := newAttemptFixture(t)
	a := f.persist(t)
	a.Metadata[0] ^= 1 // corrupt only the auxiliary status, not the signed staged release
	if err := saveFirmwareAttempt(f.root, a); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"pending.json", "verified.json"} {
		if err := f.dir.WriteFile(name, []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	trial := trialReceipt{Slot: "B", Default: "B", Kernel: f.v.release.Kernel, Assembly: strings.Repeat("d", 64)}
	f.running = runningFirmware{Version: f.v.release.Version, Platform: f.v.release.Platform, Kernel: f.v.release.Kernel, Assembly: trial.Assembly}
	calls := 0
	ops := firmwareConfirmOps{trial: func(*os.Root) (trialReceipt, error) { return trial, nil },
		healthy: func(context.Context, *os.Root) bool { return true },
		finish:  func(context.Context, trialReceipt, *os.Root) bool { calls++; return true }}
	f.p.confirmPendingFirmware(t.Context(), f.root, f.dir, ops)
	if got := f.status(t); got.Stage != "complete" || got.Reason != "status-unavailable" || calls != 1 {
		t.Fatal(got, calls)
	}
	if _, err := f.root.Lstat(firmwareFolder); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("status receipt prevented cleanup", err)
	}
	f.p.firmware.set("", "")
	if got := f.status(t); got.Stage != "failed" || got.Reason != "status-unavailable" {
		t.Fatal(got)
	}
	if err := f.p.clearFirmwareAttempt(f.root); err != nil {
		t.Fatal("ordinary next update cannot clear owned status", err)
	}
}
