package main

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFirmwareInstallRequiresConfirmation(t *testing.T) {
	p := platform{runtime: t.TempDir()}
	methods := map[string]method{}
	p.register(methods)
	for _, s := range []string{`{"release_id":"x"}`, `{"confirmed":false}`, `{"confirmed":true,"release_id":"x","path":"/other"}`} {
		if _, failure := methods["firmware.install"](t.Context(), json.RawMessage(s)); failure == nil || failure.Code != "invalid_params" {
			t.Fatal(s, failure)
		}
	}
	p.firmware.set("id", "preparing")
	if !p.firmware.active() {
		t.Fatal("lost firmware lock")
	}
	if _, e := methods["hardware.set"](t.Context(), json.RawMessage("{}")); e == nil || e.Code != "busy" {
		t.Fatal(e)
	}
}

func TestFirmwareTrialIdentity(t *testing.T) {
	hash := strings.Repeat("a", 64)
	r := trialReceipt{"B", "B", "6.18", hash}
	good := "root=/dev/mmcblk0p7 k2_dev_origin=A"
	if !r.matches(good, hash, "6.18") {
		t.Fatal("valid firmware trial")
	}
	for _, bad := range []string{"", good + " root=/dev/mmcblk0p6", good + " k2_dev_origin=A", strings.Replace(good, "p7", "p6", 1), "root=/dev/mmcblk0p7"} {
		if r.matches(bad, hash, "6.18") {
			t.Fatal(bad)
		}
	}
	if r.matches(good, hash, "old") || r.matches(good, strings.Repeat("b", 64), "6.18") {
		t.Fatal("wrong target")
	}
}

func TestHandoffOnlyVerifiedFirstMember(t *testing.T) {
	const script = "print(123)"
	var compressed bytes.Buffer
	z := gzip.NewWriter(&compressed)
	fmt.Fprintf(z, "070701%08x%08x%032x%08x%032x%08x%08x", 1, 0100600, 0, len(script), 0, 11, 0)
	z.Write([]byte("handoff.py\x00\x00\x00\x00" + script))
	if e := z.Close(); e != nil {
		t.Fatal(e)
	}
	verifyInstallerFixture(t, compressed.Bytes(), script)
}

func TestAssembledInstaller(t *testing.T) {
	name := os.Getenv("K2_TEST_INSTALLER")
	if name == "" {
		t.Skip("provide a local installer.cpio.gz")
	}
	data, e := os.ReadFile(name)
	if e != nil {
		t.Fatal(e)
	}
	verifyInstallerFixture(t, data, "def verify_reservations(")
}

func verifyInstallerFixture(t *testing.T, data []byte, want string) {
	root, e := os.OpenRoot(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	defer root.Close()
	if e = root.WriteFile("installer.cpio.gz", data, 0600); e != nil {
		t.Fatal(e)
	}
	if prepareInstaller(root, t.TempDir(), strings.Repeat("a", 64)) == nil {
		t.Fatal("bad hash")
	}
	ram := t.TempDir()
	if e = prepareInstaller(root, ram, fmt.Sprintf("%x", sha256.Sum256(data))); e != nil {
		t.Fatal(e)
	}
	script, e := os.ReadFile(filepath.Join(ram, "handoff.py"))
	if e != nil {
		t.Fatal("script", e)
	}
	if bytes.HasPrefix(script, []byte("PK\x03\x04")) {
		archive, err := zip.NewReader(bytes.NewReader(script), int64(len(script)))
		if err != nil {
			t.Fatal("installer zipapp", err)
		}
		entry, err := archive.Open("__main__.py")
		if err != nil {
			t.Fatal("installer zipapp entry", err)
		}
		defer entry.Close()
		script, err = io.ReadAll(io.LimitReader(entry, 65537))
		if err != nil || len(script) > 65536 {
			t.Fatal("installer entry exceeds test limit", err)
		}
	}
	if !bytes.Contains(script, []byte(want)) {
		t.Fatal("expected installer entry missing")
	}
}

func TestRetireFirmwareWithoutBackup(t *testing.T) {
	root, dir := firmwareStageForRetirement(t)
	if err := retireFirmware(root, dir, "test"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{firmwareFolder, retiredFolder, ".k2-previous-test.ext4"} {
		if _, err := root.Lstat(name); !os.IsNotExist(err) {
			t.Fatal("unexpected file after retirement", name, err)
		}
	}
}

func TestRetireFirmwareKeepsLegacyBackup(t *testing.T) {
	root, dir := firmwareStageForRetirement(t)
	if err := dir.WriteFile("previous-writable.ext4", []byte("legacy"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := retireFirmware(root, dir, "test"); err != nil {
		t.Fatal(err)
	}
	if b, err := root.ReadFile(".k2-previous-test.ext4"); err != nil || string(b) != "legacy" {
		t.Fatal("lost legacy backup", err)
	}
}

func TestRetireFirmwarePreservesConflictingBackups(t *testing.T) {
	root, dir := firmwareStageForRetirement(t)
	if err := dir.WriteFile("previous-writable.ext4", []byte("legacy"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile(".k2-previous-test.ext4", []byte("saved"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := retireFirmware(root, dir, "test"); err == nil {
		t.Fatal("accepted conflicting backups")
	}
	for path, want := range map[string]string{
		".k2-previous-test.ext4":                   "saved",
		firmwareFolder + "/previous-writable.ext4": "legacy",
		firmwareFolder + "/pending.json":           "pending.json",
	} {
		if b, err := root.ReadFile(path); err != nil || string(b) != want {
			t.Fatal("changed", path, err)
		}
	}
}

func firmwareStageForRetirement(t *testing.T) (*os.Root, *os.Root) {
	t.Helper()
	root, e := os.OpenRoot(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { root.Close() })
	if e = root.Mkdir(firmwareFolder, 0700); e != nil {
		t.Fatal(e)
	}
	dir, e := root.OpenRoot(firmwareFolder)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { dir.Close() })
	for _, file := range []string{"automatic-packages", "rootfs.ext4", "boot.img", "firmware.zip", "installer.cpio.gz", "latest.json.sig", "latest.json", "verified.json", "pending.json"} {
		if e = dir.WriteFile(file, []byte(file), 0600); e != nil {
			t.Fatal(e)
		}
	}
	return root, dir
}

func TestFirmwareRequiresColdHeaters(t *testing.T) {
	var zero, hot = 0.0, 1.0
	for _, h := range []heaterStatus{{}, {nil, &zero}, {&hot, &zero}, {&zero, &hot}} {
		if h.off() {
			t.Fatal("accepted heater", h)
		}
	}
	if !(heaterStatus{&zero, &zero}).off() {
		t.Fatal("rejected zero")
	}
}

func TestPromotionRetry(t *testing.T) {
	for _, tc := range []struct {
		saved, current string
		need, valid    bool
	}{
		{"B", "A", true, true}, {"B", "B", false, true}, {"A", "A", false, true},
		{"A", "B", false, false}, {"B", "", false, false},
	} {
		r := trialReceipt{Slot: "B", Default: tc.saved}
		if need, valid := r.promotion(tc.current); need != tc.need || valid != tc.valid {
			t.Fatalf("%+v got %v %v", tc, need, valid)
		}
	}
}

func TestRetirementRetry(t *testing.T) {
	root, dir := firmwareStageForRetirement(t)
	if err := root.WriteFile(".k2-previous-test.ext4", []byte("saved"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := dir.WriteFile("pending.json", nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := retireFirmware(root, dir, "test"); err != nil {
		t.Fatal(err)
	}
	if err := root.Mkdir(retiredFolder, 0700); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile(retiredFolder+"/verified.json", nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := cleanRetired(root); err != nil {
		t.Fatal(err)
	}
	if b, err := root.ReadFile(".k2-previous-test.ext4"); err != nil || string(b) != "saved" {
		t.Fatal("lost backup", err)
	}
}
