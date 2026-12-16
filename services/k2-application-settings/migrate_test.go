package main

import (
	"os"
	"path/filepath"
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
		base + "/touchscreen", base + "/camera", base + "/creality-bridge"} {
		if err := storage.MkdirAll(name, 0750); err != nil {
			t.Fatal(err)
		}
	}
	config, err := os.OpenRoot(filepath.Join(storage.Name(), base))
	if err != nil {
		t.Fatal(err)
	}
	defer config.Close()
	writeConfig(t, config, "touchscreen/native-screen.cfg", "custom screen")
	writeConfig(t, config, "touchscreen/native-screen-settings.json", "custom preferences")
	writeConfig(t, config, "k2-unlocked-services/native-screen.cfg", "flat screen")
	writeConfig(t, config, "camera/camera.json", "custom camera")
	writeConfig(t, config, "creality-bridge/creality-bridge.json", "custom bridge")
	writeConfig(t, config, "camera/notes.txt", "keep this")
	writeConfig(t, config, "k2-unlocked-services/camera.json", "newer camera")
	if err := migrateServiceConfig(config, storage); err == nil {
		t.Fatal("accepted conflicting service config")
	}
	expectConfig(t, config, "touchscreen/native-screen.cfg", "custom screen")
	if err := config.Remove("k2-unlocked-services/native-screen.cfg"); err != nil {
		t.Fatal(err)
	}
	if err := config.Remove("k2-unlocked-services/camera.json"); err != nil {
		t.Fatal(err)
	}
	if err := migrateServiceConfig(config, storage); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"touchscreen.cfg":             "custom screen",
		"native-screen-settings.json": "custom preferences",
		"camera.json":                 "custom camera",
		"creality-bridge.json":        "custom bridge",
	} {
		expectConfig(t, config, "k2-unlocked-services/"+name, content)
	}
	expectConfig(t, config, "camera/notes.txt", "keep this")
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
	if err := config.Mkdir("backups", 0750); err != nil {
		t.Fatal(err)
	}
	if err := config.MkdirAll("printer/klipper/macros", 0770); err != nil {
		t.Fatal(err)
	}
	writeConfig(t, config, "backups/old.tar.gz", "older backup")
	for name, value := range map[string]string{
		"printer/klipper/printer.cfg":                  "#*# saved calibration",
		"printer/klipper/custom.cfg":                   "local macro",
		"printer/klipper/macros/user.cfg":              "nested user macro",
		"printer/moonraker/moonraker.conf":             "local API settings",
		"printer/touchscreen/native-screen.cfg":        "screen setting",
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
		"touchscreen/native-screen.cfg":        "screen setting",
		"camera/camera.json":                   "camera setting",
		"creality-bridge/creality-bridge.json": "bridge setting",
	} {
		expectConfig(t, config, name, want)
	}
	if _, err := config.Lstat("printer"); !os.IsNotExist(err) {
		t.Fatalf("legacy tree remains: %v", err)
	}
	if _, err := config.Lstat("backups"); !os.IsNotExist(err) {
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

func TestMigrateFlatTouchscreenConfig(t *testing.T) {
	storage, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer storage.Close()
	for _, name := range []string{backupDir, ".k2-unlocked/printer_data/config/k2-unlocked-services"} {
		if err := storage.MkdirAll(name, 0750); err != nil {
			t.Fatal(err)
		}
	}
	config, err := os.OpenRoot(filepath.Join(storage.Name(), ".k2-unlocked/printer_data/config"))
	if err != nil {
		t.Fatal(err)
	}
	defer config.Close()
	writeConfig(t, config, "k2-unlocked-services/native-screen.cfg", "custom screen")
	if err := migrateServiceConfig(config, storage); err != nil {
		t.Fatal(err)
	}
	expectConfig(t, config, "k2-unlocked-services/touchscreen.cfg", "custom screen")
	if _, err := config.Lstat("k2-unlocked-services/native-screen.cfg"); !os.IsNotExist(err) {
		t.Fatalf("old config remains: %v", err)
	}
}
