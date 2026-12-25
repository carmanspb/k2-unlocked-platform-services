package main

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/bootfile"
)

type versionFixture struct {
	defaults, target, storage, state, backups *os.Root
}

func newVersionFixture(t *testing.T) versionFixture {
	t.Helper()
	open := func(path string) *os.Root {
		t.Helper()
		root, err := os.OpenRoot(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { root.Close() })
		return root
	}
	storage := open(t.TempDir())
	if err := storage.MkdirAll(backupDir, 0750); err != nil {
		t.Fatal(err)
	}
	targetDir := ".k2-unlocked/printer_data/config"
	if err := storage.MkdirAll(targetDir, 0770); err != nil {
		t.Fatal(err)
	}
	storagePath := storage.Name()
	fixture := versionFixture{
		defaults: open(t.TempDir()),
		target:   open(filepath.Join(storagePath, targetDir)),
		storage:  storage,
		state:    open(t.TempDir()),
		backups:  open(filepath.Join(storagePath, backupDir)),
	}
	writeConfig(t, fixture.defaults, "K2Plus.cfg", "plus")
	writeConfig(t, fixture.defaults, "K2Pro.cfg", "pro")
	writeConfig(t, fixture.defaults, "common.cfg", "shared")
	return fixture
}

var versionEntries = []setting{
	{Source: "{model}.cfg", Target: "printer.cfg"},
	{Source: "common.cfg", Target: "common.cfg"},
}

func writeConfig(t *testing.T, root *os.Root, name, contents string) {
	t.Helper()
	if err := root.WriteFile(name, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
}

func expectConfig(t *testing.T, root *os.Root, name, want string) {
	t.Helper()
	data, err := root.ReadFile(name)
	if err != nil || string(data) != want {
		t.Fatalf("%s = %q, %v; want %q", name, data, err, want)
	}
}

func (f versionFixture) update(t *testing.T, model, version string) error {
	t.Helper()
	return updateVersion(f.defaults, f.target, f.storage, f.state, model, versionEntries,
		version, time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
}

func (f versionFixture) archives(t *testing.T) []string {
	t.Helper()
	names, err := filepath.Glob(filepath.Join(f.backups.Name(), "*.tar.gz"))
	if err != nil {
		t.Fatal(err)
	}
	return names
}

func readArchive(t *testing.T, path string) map[string]string {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	gz, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	defer gz.Close()
	reader := tar.NewReader(gz)
	contents := make(map[string]string)
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if header.Typeflag == tar.TypeReg {
			data, err := io.ReadAll(reader)
			if err != nil {
				t.Fatal(err)
			}
			contents[header.Name] = string(data)
		}
	}
	return contents
}

func TestVersionedConfigLifecycle(t *testing.T) {
	for model, payload := range map[string]string{"K2Plus": "plus", "K2Pro": "pro"} {
		t.Run(model, func(t *testing.T) {
			f := newVersionFixture(t)
			if err := f.update(t, model, "1.0.0"); err != nil {
				t.Fatal(err)
			}
			expectConfig(t, f.target, "printer.cfg", payload)
			expectConfig(t, f.state, versionFile, "1.0.0\n")
			if len(f.archives(t)) != 0 {
				t.Fatal("backed up empty fresh install")
			}
			writeConfig(t, f.target, "printer.cfg", "user calibration")
			writeConfig(t, f.target, "custom.cfg", "user macros")
			if err := f.target.Remove("common.cfg"); err != nil {
				t.Fatal(err)
			}
			if err := f.update(t, model, "1.0.0"); err != nil {
				t.Fatal(err)
			}
			expectConfig(t, f.target, "printer.cfg", "user calibration")
			expectConfig(t, f.target, "common.cfg", "shared")
			if len(f.archives(t)) != 0 {
				t.Fatal("same-version startup created backup")
			}
			writeConfig(t, f.defaults, model+".cfg", "new "+payload)
			writeConfig(t, f.defaults, "common.cfg", "new shared")
			if err := f.update(t, model, "1.1.0_alpha1"); err != nil {
				t.Fatal(err)
			}
			expectConfig(t, f.target, "printer.cfg", "new "+payload)
			expectConfig(t, f.target, "common.cfg", "new shared")
			expectConfig(t, f.target, "custom.cfg", "user macros")
			expectConfig(t, f.state, versionFile, "1.1.0_alpha1\n")
			archives := f.archives(t)
			if len(archives) != 1 || !strings.Contains(archives[0], "k2-unlocked-before-update-1.0.0-2026-01-02_03-04-05-UTC-") {
				t.Fatalf("unexpected backups %v", archives)
			}
			info, err := os.Stat(archives[0])
			if err != nil || info.Mode().Perm() != 0640 {
				t.Fatalf("backup mode = %v, %v", info, err)
			}
			contents := readArchive(t, archives[0])
			if len(contents) != 3 || contents["config/printer.cfg"] != "user calibration" ||
				contents["config/custom.cfg"] != "user macros" ||
				contents["config/common.cfg"] != "shared" {
				t.Fatalf("incomplete old configuration snapshot: %v", contents)
			}
			writeConfig(t, f.target, "printer.cfg", "user changed after upgrade")
			if err := f.update(t, model, "1.1.0_alpha1"); err != nil {
				t.Fatal(err)
			}
			expectConfig(t, f.target, "printer.cfg", "user changed after upgrade")
			if err := f.update(t, model, "1.2.0"); err != nil {
				t.Fatal(err)
			}
			if len(f.archives(t)) != 2 {
				t.Fatal("previous backup was overwritten")
			}
		})
	}
}

func TestUnrecordedConfigUpgradeBacksUpExistingFiles(t *testing.T) {
	f := newVersionFixture(t)
	writeConfig(t, f.target, "printer.cfg", "existing calibration")
	if err := f.update(t, "K2Pro", "1.0.0"); err != nil {
		t.Fatal(err)
	}
	archives := f.archives(t)
	if len(archives) != 1 || !strings.Contains(archives[0], "k2-unlocked-before-update-unrecorded-") {
		t.Fatalf("unrecorded backup = %v", archives)
	}
	if readArchive(t, archives[0])["config/printer.cfg"] != "existing calibration" {
		t.Fatal("unrecorded settings were not backed up")
	}
	expectConfig(t, f.target, "printer.cfg", "pro")
}

func TestConfigBackupNamesDescribePurposeAndUTCDate(t *testing.T) {
	f := newVersionFixture(t)
	writeConfig(t, f.target, "printer.cfg", "existing calibration")
	now := time.Date(2026, 12, 23, 13, 45, 1, 0, time.FixedZone("test", -5*60*60))
	for range 2 {
		if err := backupPrinterConfigs(f.target, f.backups, "printer", now); err != nil {
			t.Fatal(err)
		}
	}
	archives := f.archives(t)
	if len(archives) != 2 {
		t.Fatalf("backups from the same second must remain distinct: %v", archives)
	}
	for _, archive := range archives {
		if !strings.HasPrefix(filepath.Base(archive), "k2-unlocked-before-update-printer-2026-12-23_18-45-01-UTC-") {
			t.Fatalf("backup name does not describe its purpose, scope and UTC date: %s", archive)
		}
	}
}

func TestConfigBackupFailureLeavesExistingFilesAndVersionUntouched(t *testing.T) {
	f := newVersionFixture(t)
	writeConfig(t, f.target, "printer.cfg", "old calibration")
	writeConfig(t, f.state, versionFile, "1.0.0\n")
	// Never dereference a symbolic link when archiving untrusted config contents.
	if err := f.target.Symlink("printer.cfg", "custom-link"); err != nil {
		t.Fatal(err)
	}
	if err := f.update(t, "K2Plus", "1.1.0"); err == nil {
		t.Fatal("expected unsupported backup entry to fail")
	}
	expectConfig(t, f.target, "printer.cfg", "old calibration")
	expectConfig(t, f.state, versionFile, "1.0.0\n")
	if len(f.archives(t)) != 0 {
		t.Fatal("published incomplete archive")
	}
	if _, err := f.target.Lstat("common.cfg"); !os.IsNotExist(err) {
		t.Fatal("wrote missing file before backup success")
	}
}

func TestConfigPreflightRejectsMissingSourceAndConflictingTarget(t *testing.T) {
	f := newVersionFixture(t)
	writeConfig(t, f.target, "printer.cfg", "old calibration")
	writeConfig(t, f.state, versionFile, "1.0.0\n")
	if err := f.defaults.Remove("common.cfg"); err != nil {
		t.Fatal(err)
	}
	if err := f.update(t, "K2Plus", "1.1.0"); err == nil {
		t.Fatal("expected incomplete input to fail")
	}
	writeConfig(t, f.defaults, "common.cfg", "common")
	if err := f.target.Mkdir("common.cfg", 0770); err != nil {
		t.Fatal(err)
	}
	if err := f.update(t, "K2Plus", "1.1.0"); err == nil {
		t.Fatal("expected conflicting target to fail")
	}
	if len(f.archives(t)) != 0 {
		t.Fatal("created backup for invalid update")
	}
	expectConfig(t, f.target, "printer.cfg", "old calibration")
	expectConfig(t, f.state, versionFile, "1.0.0\n")
}

func TestMissingBundledVersionKeepsLegacyProvisioning(t *testing.T) {
	f := newVersionFixture(t)
	writeConfig(t, f.target, "printer.cfg", "old configuration")
	if err := provisionVersioned(f.defaults, f.target, f.storage, "K2Pro", versionEntries); err != nil {
		t.Fatal(err)
	}
	expectConfig(t, f.target, "printer.cfg", "old configuration")
	expectConfig(t, f.target, "common.cfg", "shared")
	if len(f.archives(t)) != 0 {
		t.Fatal("legacy provision created backup")
	}
}

func TestConfigVersionValidation(t *testing.T) {
	f := newVersionFixture(t)
	for _, version := range []string{"", "../escape", "1.0.0\n2.0.0", "1 2"} {
		writeConfig(t, f.defaults, versionFile, version)
		if _, err := readVersion(f.defaults, false); err == nil {
			t.Fatalf("accepted invalid version %q", version)
		}
	}
	writeConfig(t, f.defaults, versionFile, "1.0.0_alpha1\n")
	if got, err := readVersion(f.defaults, false); got != "1.0.0_alpha1" || err != nil {
		t.Fatalf("version = %q, %v", got, err)
	}
	if err := bootfile.Publish(f.state, versionFile, []byte("1.0.0\n"), 0644, false); err != nil {
		t.Fatal(err)
	}
	if _, err := readVersion(f.state, true); err == nil {
		t.Fatal("accepted nonprivate state")
	}
}

func TestConfigChangedAfterPreflightIsNotReplaced(t *testing.T) {
	f := newVersionFixture(t)
	writeConfig(t, f.target, "printer.cfg", "old")
	plan, err := planSettings(f.defaults, f.target, "K2Plus", versionEntries)
	if err != nil {
		t.Fatal(err)
	}
	if err := backupPrinterConfigs(f.target, f.backups, "1.0.0", time.Now()); err != nil {
		t.Fatal(err)
	}
	writeConfig(t, f.target, "printer.cfg", "new edits during update")
	if err := applySettings(f.target, plan, true); err == nil {
		t.Fatal("accepted changed file after snapshot")
	}
	expectConfig(t, f.target, "printer.cfg", "new edits during update")
	if len(f.archives(t)) != 1 {
		t.Fatal("verified backup lost after replacement failure")
	}
}

func TestAppliedVersionDirectoryLivesOnRootfs(t *testing.T) {
	rootfs, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer rootfs.Close()
	if err := rootfs.MkdirAll("var/lib", 0755); err != nil {
		t.Fatal(err)
	}
	state, err := openStateDirAt(rootfs)
	if err != nil {
		t.Fatal(err)
	}
	if err := bootfile.Publish(state, versionFile, []byte("1.0.0\n"), 0600, false); err != nil {
		t.Fatal(err)
	}
	state.Close()
	expectConfig(t, rootfs, "var/lib/k2-unlocked/application-settings/config-version", "1.0.0\n")

	if err := rootfs.RemoveAll("var/lib/k2-unlocked"); err != nil {
		t.Fatal(err)
	}
	if err := rootfs.Symlink(".", "var/lib/k2-unlocked"); err != nil {
		t.Fatal(err)
	}
	if state, err := openStateDirAt(rootfs); err == nil {
		state.Close()
		t.Fatal("followed symbolic link into version state")
	}
}

func TestWritableBackupDirectoryRejectsConfigUpgrade(t *testing.T) {
	f := newVersionFixture(t)
	writeConfig(t, f.target, "printer.cfg", "old calibration")
	writeConfig(t, f.state, versionFile, "1.0.0\n")
	if err := f.backups.Chmod(".", 0770); err != nil {
		t.Fatal(err)
	}
	if err := f.update(t, "K2Plus", "1.1.0"); err == nil {
		t.Fatal("accepted a backup directory writable by users")
	}
	expectConfig(t, f.target, "printer.cfg", "old calibration")
	expectConfig(t, f.state, versionFile, "1.0.0\n")
	if len(f.archives(t)) != 0 {
		t.Fatal("published backup in unsafe directory")
	}
}

func TestConfigArchiveOmitsBackupsAndSecrets(t *testing.T) {
	f := newVersionFixture(t)
	for _, dir := range []string{"backups", "legacy"} {
		if err := f.target.MkdirAll(dir, 0750); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"backups/previous.tar.gz", "legacy/key.TK", "moonraker.secrets", ".moonraker.secrets"} {
		writeConfig(t, f.target, name, "private")
	}
	writeConfig(t, f.target, "printer.cfg", "saved")
	if err := backupPrinterConfigs(f.target, f.backups, "previous", time.Now()); err != nil {
		t.Fatal(err)
	}
	matches, err := filepath.Glob(filepath.Join(f.backups.Name(), "k2-unlocked-before-update-previous-*.tar.gz"))
	if err != nil || len(matches) != 1 {
		t.Fatal(matches, err)
	}
	files := readArchive(t, matches[0])
	if len(files) != 1 || string(files["config/printer.cfg"]) != "saved" {
		t.Fatal("unexpected archive", files)
	}
	if err := f.target.Link("legacy/key.TK", "public.cfg"); err != nil {
		t.Fatal(err)
	}
	if err := backupPrinterConfigs(f.target, f.backups, "next", time.Now()); err == nil {
		t.Fatal("archived a hard link")
	}
}
