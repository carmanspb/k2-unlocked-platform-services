package main

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestMigrateServiceConfigPreservesSettingsAndRejectsCollision(t *testing.T) {
	storage, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer storage.Close()
	base := ".k2-unlocked/printer_data/config"
	for _, name := range []string{backupDir, base + "/k2-unlocked-services",
		base + "/camera", base + "/creality-bridge"} {
		if err := storage.MkdirAll(name, 0750); err != nil {
			t.Fatal(err)
		}
	}
	config, err := os.OpenRoot(filepath.Join(storage.Name(), base))
	if err != nil {
		t.Fatal(err)
	}
	defer config.Close()
	writeConfig(t, config, "camera/camera.json", "custom camera")
	writeConfig(t, config, "creality-bridge/creality-bridge.json", "custom bridge")
	writeConfig(t, config, "camera/notes.txt", "keep this")
	writeConfig(t, config, "k2-unlocked-services/creality-bridge.json", "newer bridge")
	if err := migrateServiceConfig(config, storage); err == nil {
		t.Fatal("accepted conflicting service config")
	}
	if err := config.Remove("k2-unlocked-services/creality-bridge.json"); err != nil {
		t.Fatal(err)
	}
	if err := migrateServiceConfig(config, storage); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"creality-bridge.json": "custom bridge",
	} {
		expectConfig(t, config, "k2-unlocked-services/"+name, content)
	}
	expectConfig(t, config, "camera/notes.txt", "keep this")
	expectConfig(t, config, "camera/camera.json", "custom camera")
	if err := migrateServiceConfig(config, storage); err != nil {
		t.Fatal(err)
	}
}

func TestMigrateLegacyConfigPreservesLocalSettings(t *testing.T) {
	storage, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer storage.Close()
	if err := storage.MkdirAll(backupDir, 0750); err != nil {
		t.Fatal(err)
	}
	configPath := ".k2-unlocked/printer_data/config"
	for _, component := range []string{"klipper", "moonraker", "touchscreen", "camera", "creality-bridge"} {
		if err := storage.MkdirAll(filepath.Join(configPath, "printer", component), 0770); err != nil {
			t.Fatal(err)
		}
		if component != "klipper" && component != "moonraker" {
			if err := storage.MkdirAll(filepath.Join(configPath, component), 0770); err != nil {
				t.Fatal(err)
			}
		}
	}
	config, err := os.OpenRoot(filepath.Join(storage.Name(), configPath))
	if err != nil {
		t.Fatal(err)
	}
	defer config.Close()
	if err := storage.MkdirAll(".k2-unlocked/printer_data/backups", 0750); err != nil {
		t.Fatal(err)
	}
	if err := config.MkdirAll("printer/klipper/macros", 0770); err != nil {
		t.Fatal(err)
	}
	writeConfig(t, storage, ".k2-unlocked/printer_data/backups/old.tar.gz", "older backup")
	for name, value := range map[string]string{
		"printer/klipper/printer.cfg":                  "#*# saved calibration",
		"printer/klipper/custom.cfg":                   "local macro",
		"printer/klipper/macros/user.cfg":              "nested user macro",
		"printer/moonraker/moonraker.conf":             "local API settings",
		"printer/touchscreen/touchscreen.cfg":          "screen setting",
		"printer/camera/camera.json":                   "camera setting",
		"printer/creality-bridge/creality-bridge.json": "bridge setting",
	} {
		writeConfig(t, config, name, value)
	}
	if err := migrateLegacyConfig(config, storage); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"printer.cfg":                          "#*# saved calibration",
		"custom.cfg":                           "local macro",
		"macros/user.cfg":                      "nested user macro",
		"moonraker.conf":                       "local API settings",
		"touchscreen/touchscreen.cfg":          "screen setting",
		"camera/camera.json":                   "camera setting",
		"creality-bridge/creality-bridge.json": "bridge setting",
	} {
		expectConfig(t, config, name, want)
	}
	if _, err := config.Lstat("printer"); !os.IsNotExist(err) {
		t.Fatalf("legacy tree remains: %v", err)
	}
	if _, err := storage.Lstat(".k2-unlocked/printer_data/backups/old.tar.gz"); !os.IsNotExist(err) {
		t.Fatalf("legacy backups remain: %v", err)
	}
	expectConfig(t, storage, backupDir+"/old.tar.gz", "older backup")
	if err := migrateLegacyConfig(config, storage); err != nil {
		t.Fatalf("repeat migration: %v", err)
	}
	backups, err := os.OpenRoot(filepath.Join(storage.Name(), backupDir))
	if err != nil {
		t.Fatal(err)
	}
	defer backups.Close()
	archive, err := backups.Open(".")
	if err != nil {
		t.Fatal(err)
	}
	entries, err := archive.ReadDir(-1)
	archive.Close()
	if err != nil || len(entries) != 2 {
		t.Fatalf("migration backup = %v, %v", entries, err)
	}
}

func TestMigrateLegacyConfigRejectsCollisionWithoutMovingFiles(t *testing.T) {
	storage, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer storage.Close()
	configPath := ".k2-unlocked/printer_data/config"
	if err := storage.MkdirAll(configPath+"/printer/klipper", 0770); err != nil {
		t.Fatal(err)
	}
	if err := storage.MkdirAll(backupDir, 0750); err != nil {
		t.Fatal(err)
	}
	config, err := os.OpenRoot(filepath.Join(storage.Name(), configPath))
	if err != nil {
		t.Fatal(err)
	}
	defer config.Close()
	writeConfig(t, config, "printer/klipper/printer.cfg", "saved calibration")
	writeConfig(t, config, "printer.cfg", "different local settings")
	if err := migrateLegacyConfig(config, storage); err == nil {
		t.Fatal("expected collision to stop migration")
	}
	expectConfig(t, config, "printer/klipper/printer.cfg", "saved calibration")
	expectConfig(t, config, "printer.cfg", "different local settings")
}

func TestUpgradePreparesBackupsBeforeLayoutRestart(t *testing.T) {
	f := newVersionFixture(t)
	if err := f.target.Chmod(".", os.ModeSetgid|0770); err != nil {
		t.Fatal(err)
	}
	if err := f.target.Remove("backups"); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	const old = ".k2-unlocked/printer_data/backups"
	if err := f.storage.MkdirAll(old, 0750); err != nil {
		t.Fatal(err)
	}
	if err := f.storage.WriteFile(old+"/old.tar.gz", []byte("earlier"), 0640); err != nil {
		t.Fatal(err)
	}
	writeConfig(t, f.storage, old+"/registration.tk", "private")
	writeConfig(t, f.target, "moonraker.conf", "my settings")
	writeConfig(t, f.target, "printer.cfg", "my printer")
	if err := migrateLegacyConfig(f.target, f.storage); err != nil {
		t.Fatal(err)
	}
	if err := updateScope(f.defaults, f.target, f.storage, f.state, "K2Plus", "moonraker", []setting{{Source: "common.cfg", Target: "moonraker.conf"}}, true); err != nil {
		t.Fatal(err)
	}
	expectConfig(t, f.target, "backups/old.tar.gz", "earlier")
	expectConfig(t, f.storage, old+"/registration.tk", "private")
	matches, err := filepath.Glob(filepath.Join(f.target.Name(), "backups/k2-unlocked-before-update-moonraker-*.tar.gz"))
	if err != nil || len(matches) != 1 {
		t.Fatal(matches, err)
	}
	checkBackupPermissions(t, f, filepath.Base(matches[0]))
	files := readArchive(t, matches[0])
	if len(files) != 1 || string(files["config/moonraker.conf"]) != "my settings" {
		t.Fatal("unexpected scope", files)
	}
}

func checkBackupPermissions(t *testing.T, f versionFixture, current string) {
	t.Helper()
	parent, err := f.target.Stat(".")
	if err != nil {
		t.Fatal(err)
	}
	entries, err := readDirectory(f.target, "backups")
	if err != nil || len(entries) != 2 {
		t.Fatal(entries, err)
	}
	for _, name := range []string{"backups", "backups/old.tar.gz", "backups/" + current} {
		info, err := f.target.Lstat(name)
		if err != nil {
			t.Fatal(err)
		}
		stat := info.Sys().(*syscall.Stat_t)
		want := os.FileMode(0640)
		if name == "backups" {
			want = os.ModeDir | sharedBackupMode
		}
		if int(stat.Uid) != os.Geteuid() || stat.Gid != parent.Sys().(*syscall.Stat_t).Gid || info.Mode() != want {
			t.Fatal("wrong backup ownership or mode", name, info)
		}
	}
}

func TestBackupMigrationRejectsUnsafePaths(t *testing.T) {
	const old = ".k2-unlocked/printer_data/backups"
	for _, kind := range []string{"destination symlink", "group writable", "source symlink", "collision"} {
		t.Run(kind, func(t *testing.T) {
			f := newVersionFixture(t)
			if err := f.storage.MkdirAll(old, 0750); err != nil {
				t.Fatal(err)
			}
			writeConfig(t, f.storage, old+"/a.tar.gz", "old")
			switch kind {
			case "destination symlink":
				if err := f.target.Remove("backups"); err != nil {
					t.Fatal(err)
				}
				if err := f.target.Symlink(".", "backups"); err != nil {
					t.Fatal(err)
				}
			case "group writable":
				if err := f.target.Chmod("backups", 0770); err != nil {
					t.Fatal(err)
				}
			case "source symlink":
				if err := f.storage.Symlink("a.tar.gz", old+"/b.tar.gz"); err != nil {
					t.Fatal(err)
				}
			case "collision":
				writeConfig(t, f.target, "backups/b.tar.gz", "current")
				writeConfig(t, f.storage, old+"/b.tar.gz", "previous")
			}
			if err := migrateLegacyConfig(f.target, f.storage); err == nil {
				t.Fatal("accepted unsafe backup migration")
			}
			expectConfig(t, f.storage, old+"/a.tar.gz", "old")
			if kind == "collision" {
				expectConfig(t, f.target, "backups/b.tar.gz", "current")
				expectConfig(t, f.storage, old+"/b.tar.gz", "previous")
			}
		})
	}
}
