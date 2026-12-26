package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
)

func TestAssembledConfigBackupsGroup(t *testing.T) {
	file, err := os.ReadFile("layout-assembled.json")
	if err != nil {
		t.Fatal(err)
	}
	var plan manifest
	if err := json.Unmarshal(file, &plan); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, entry := range plan.Directories {
		switch entry.Path {
		case managedRoot + "/printer_data/backups":
			t.Fatal("obsolete sibling backup directory")
		case managedRoot + "/printer_data/config/backups":
			if entry.User != "root" || entry.Group != "k2-config" || entry.Mode != "3770" {
				t.Fatalf("unsafe assembled backup directory: %+v", entry)
			}
			found = true
		}
	}
	if !found {
		t.Fatal("missing config backups directory")
	}
}

func TestLayoutResolvesNamedOwners(t *testing.T) {
	plan, err := parseLayout([]byte(`{"directories":[
		{"path":".k2-unlocked","mode":"0711","user":"root","group":"root"}
	]}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	root := plan.dirs[0]
	if root.uid == nil || *root.uid != 0 || root.gid == nil || *root.gid != 0 {
		t.Fatalf("root ownership was not resolved: %+v", root)
	}
	if _, err := parseLayout([]byte(`{"directories":[
		{"path":".k2-unlocked","mode":"0711","user":"root","uid":0}
	]}`), nil); err == nil {
		t.Fatal("expected ambiguous ownership to be rejected")
	}
}

func TestRepairPreservesData(t *testing.T) {
	mount := t.TempDir()
	root, err := os.OpenRoot(mount)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.MkdirAll(managedRoot+"/printer_data/config", 0755); err != nil {
		t.Fatal(err)
	}
	cfg := managedRoot + "/printer_data/config/printer.cfg"
	conflict := managedRoot + "/printer_data/logs"
	for path, content := range map[string]string{cfg: "calibrated", conflict: "old logs"} {
		if err := root.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	plan, err := loadLayout("layout.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := repair(root, mount, os.Geteuid(), os.Getegid(), plan); err != nil {
			t.Fatal(err)
		}
	}
	if info, err := root.Lstat(managedRoot + "/printer_data/config/backups"); err != nil || info.Mode() != os.ModeDir|os.ModeSetgid|os.ModeSticky|0770 {
		t.Fatalf("config backups = %v, %v", info, err)
	}
	content, err := root.ReadFile(cfg)
	if err != nil || string(content) != "calibrated" {
		t.Fatalf("live settings = %q, %v", content, err)
	}
	backups, err := filepath.Glob(filepath.Join(mount, conflict+".k2-preserved-*"))
	if err != nil || len(backups) != 1 {
		t.Fatalf("preserved paths = %v, %v", backups, err)
	}
	content, err = os.ReadFile(backups[0])
	if err != nil || string(content) != "old logs" {
		t.Fatalf("preserved file = %q, %v", content, err)
	}
	if _, err := root.Lstat(managedRoot + "/printer_data/config/k2-unlocked-services"); err != nil {
		t.Fatalf("missing service config directory: %v", err)
	}
	link, err := root.Readlink(managedRoot + "/printer_data/gcodes")
	if err != nil || link != filepath.Join(mount, "printer_data/gcodes") {
		t.Fatalf("G-code target = %q, %v", link, err)
	}
}

func TestCustomLayout(t *testing.T) {
	plan, err := parseLayout([]byte(`{
		"directories": [
			{"path":".k2-unlocked/extras","mode":"2770","application":"custom"},
			{"path":".k2-unlocked","mode":"0755"}
		],
		"shared_directories":["recordings/finished","recordings"],
		"links":[{"path":".k2-unlocked/media","target":"recordings/finished"}]
	}`), []string{"custom"})
	if err != nil {
		t.Fatal(err)
	}
	mount := t.TempDir()
	root, err := os.OpenRoot(mount)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := repair(root, mount, os.Geteuid(), os.Getegid(), plan); err != nil {
		t.Fatal(err)
	}
	info, err := root.Stat(".k2-unlocked/extras")
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode() & (os.ModePerm | os.ModeSetgid); got != os.ModeSetgid|0770 {
		t.Fatalf("directory mode = %v", got)
	}
	got, err := root.Readlink(".k2-unlocked/media")
	if err != nil || got != filepath.Join(mount, "recordings/finished") {
		t.Fatalf("media link = %q, %v", got, err)
	}
	if err := plan.verifyWebLayout(); err == nil {
		t.Fatal("accepted web selection without a declared state directory")
	}
}

func TestDirectoryOwnershipOverridesDefaults(t *testing.T) {
	uid, gid := os.Geteuid(), os.Getegid()
	raw := fmt.Sprintf(`{"directories":[{"path":".k2-unlocked","mode":"0750","uid":%d,"gid":%d}]}`, uid, gid)
	plan, err := parseLayout([]byte(raw), nil)
	if err != nil {
		t.Fatal(err)
	}
	mount := t.TempDir()
	root, err := os.OpenRoot(mount)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := repair(root, mount, uid+1, gid+1, plan); err != nil {
		t.Fatal(err)
	}
	info, err := root.Stat(managedRoot)
	if err != nil {
		t.Fatal(err)
	}
	owner := info.Sys().(*syscall.Stat_t)
	if int(owner.Uid) != uid || int(owner.Gid) != gid || info.Mode().Perm() != 0750 {
		t.Fatalf("directory uid:gid = %d:%d, permissions = %o", owner.Uid, owner.Gid, info.Mode().Perm())
	}
}

func TestRejectInvalidLayouts(t *testing.T) {
	const root = `{"path":".k2-unlocked","mode":"0755"}`
	for name, raw := range map[string]string{
		"escaping directory":            `{"directories":[` + root + `,{"path":".k2-unlocked/../elsewhere","mode":"0755"}]}`,
		"missing parent":                `{"directories":[` + root + `,{"path":".k2-unlocked/missing/child","mode":"0755"}]}`,
		"duplicate entry":               `{"directories":[` + root + `,` + root + `]}`,
		"negative owner":                `{"directories":[{"path":".k2-unlocked","mode":"0755","uid":-1}]}`,
		"unsupported mode":              `{"directories":[` + root + `,{"path":".k2-unlocked/setuid","mode":"4755"}]}`,
		"undeclared link target":        `{"directories":[` + root + `],"links":[{"path":".k2-unlocked/media","target":"recordings"}]}`,
		"absolute shared path":          `{"directories":[` + root + `],"shared_directories":["/etc"]}`,
		"undeclared shared permissions": `{"directories":[` + root + `],"shared_directory_permissions":[{"path":"printer_data","mode":"2775","user":"root","group":"root"}]}`,
		"invalid shared mode":           `{"directories":[` + root + `],"shared_directories":["printer_data"],"shared_directory_permissions":[{"path":"printer_data","mode":"4775","user":"root","group":"root"}]}`,
		"missing shared owner":          `{"directories":[` + root + `],"shared_directories":["printer_data"],"shared_directory_permissions":[{"path":"printer_data","mode":"2775","group":"root"}]}`,
		"unknown field":                 `{"directories":[` + root + `],"execute":"ignored"}`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := parseLayout([]byte(raw), nil); err == nil {
				t.Fatal("accepted invalid layout")
			}
		})
	}
}

func TestSharedTimelapsePermissions(t *testing.T) {
	mount := t.TempDir()
	root, err := os.OpenRoot(mount)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	group, err := user.LookupGroupId(strconv.Itoa(os.Getegid()))
	if err != nil {
		t.Fatal(err)
	}
	raw := fmt.Sprintf(`{"directories":[{"path":".k2-unlocked","mode":"0755"}],"shared_directories":["printer_data","printer_data/timelapse","printer_data/gcodes"],"shared_directory_permissions":[{"path":"printer_data/timelapse","mode":"2775","user":%q,"group":%q}]}`, account.Username, group.Name)
	plan, err := parseLayout([]byte(raw), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"printer_data/timelapse", "printer_data/gcodes"} {
		if err := root.MkdirAll(path, 0755); err != nil {
			t.Fatal(err)
		}
	}
	path := "printer_data/timelapse/existing.mp4"
	if err := root.WriteFile(path, []byte("existing recording"), 0600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := repair(root, mount, os.Geteuid(), os.Getegid(), plan); err != nil {
			t.Fatal(err)
		}
	}
	info, err := root.Stat("printer_data/timelapse")
	if err != nil || info.Mode()&(os.ModePerm|os.ModeSetgid) != os.ModeSetgid|0775 {
		t.Fatalf("timelapse: %v, %v", info, err)
	}
	info, err = root.Stat("printer_data/gcodes")
	if err != nil || info.Mode()&(os.ModePerm|os.ModeSetgid) != 0755 {
		t.Fatalf("gcodes: %v, %v", info, err)
	}
	data, err := root.ReadFile(path)
	if err != nil || string(data) != "existing recording" {
		t.Fatalf("recording: %q, %v", data, err)
	}
	info, err = root.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("recording mode: %v, %v", info, err)
	}
}

func TestSharedPermissionsRejectConflict(t *testing.T) {
	mount := t.TempDir()
	root, err := os.OpenRoot(mount)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.Mkdir("printer_data", 0755); err != nil {
		t.Fatal(err)
	}
	if err := root.Symlink("elsewhere", "printer_data/timelapse"); err != nil {
		t.Fatal(err)
	}
	plan := layout{shared: []string{"printer_data", "printer_data/timelapse"}, sharedPermissions: map[string]sharedPermission{"printer_data/timelapse": {mode: os.ModeSetgid | 0775, uid: os.Geteuid(), gid: os.Getegid()}}}
	if err := repair(root, mount, os.Geteuid(), os.Getegid(), plan); err == nil {
		t.Fatal("accepted shared symlink")
	}
	if _, err := root.Readlink("printer_data/timelapse"); err != nil {
		t.Fatal("shared symlink was changed", err)
	}
}

func TestAssembledBridgeDirectoriesAreOptional(t *testing.T) {
	data, err := os.ReadFile("layout-assembled.json")
	if err != nil {
		t.Fatal(err)
	}
	var source manifest
	if err := json.Unmarshal(data, &source); err != nil {
		t.Fatal(err)
	}
	var isolated manifest
	bridgeCount := 0
	for _, dir := range source.Directories {
		if dir.Path == managedRoot {
			if dir.Mode != "0751" || dir.Group != "moonraker" || dir.User != "root" {
				t.Fatalf("assembled root must be readable by the timelapse recorder: %+v", dir)
			}
			// The printer package provisions the moonraker account. Use a numeric
			// stand-in so this test needs no host service accounts.
			moonrakerGID := 411
			dir.Group, dir.GID = "", &moonrakerGID
			isolated.Directories = append(isolated.Directories, dir)
		}
		if dir.Path == ".k2-unlocked/scratch/creality-bridge" && (dir.Mode != "0700" || dir.User != "creality-bridge" || dir.Group != "creality-bridge" || dir.Application != "creality-bridge") {
			t.Fatalf("Bridge scratch must be private and application-owned: %+v", dir)
		}
		if dir.User == "creality-bridge" || dir.Group == "creality-bridge" {
			bridgeCount++
			if dir.Application != "creality-bridge" {
				t.Fatalf("untagged Bridge directory: %s", dir.Path)
			}
			isolated.Directories = append(isolated.Directories, dir)
		}
	}
	if bridgeCount != 2 {
		t.Fatalf("expected Bridge state and scratch directories, got %d", bridgeCount)
	}
	encoded, err := json.Marshal(isolated)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := parseLayout(encoded, []string{})
	if err != nil || len(plan.dirs) != 1 {
		t.Fatalf("excluded Bridge must not resolve its account: %+v, %v", plan, err)
	}
}

func TestAssembledGcodePermissions(t *testing.T) {
	const path = "printer_data/gcodes"
	raw, err := os.ReadFile("layout-assembled.json")
	if err != nil {
		t.Fatal(err)
	}
	var source manifest
	if err := json.Unmarshal(raw, &source); err != nil {
		t.Fatal(err)
	}
	// Keep the shipped shared paths, substituting host identities only after
	// checking the printer's ownership contract.
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	group, err := user.LookupGroupId(strconv.Itoa(os.Getegid()))
	if err != nil {
		t.Fatal(err)
	}
	for i, entry := range source.SharedPermissions {
		if entry.Path == path && (entry.User != "root" || entry.Group != "klipper") {
			t.Fatalf("unexpected G-code ownership: %+v", entry)
		}
		source.SharedPermissions[i].User = account.Username
		source.SharedPermissions[i].Group = group.Name
	}
	var isolated manifest
	if err := json.Unmarshal([]byte(`{"directories":[{"path":".k2-unlocked","mode":"0755"}]}`), &isolated); err != nil {
		t.Fatal(err)
	}
	isolated.Shared, isolated.SharedPermissions = source.Shared, source.SharedPermissions
	raw, err = json.Marshal(isolated)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := parseLayout(raw, nil)
	if err != nil {
		t.Fatal(err)
	}
	mount := t.TempDir()
	root, err := os.OpenRoot(mount)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.MkdirAll(path, 0755); err != nil {
		t.Fatal(err)
	}
	const file = path + "/stock.gcode"
	if err := root.WriteFile(file, []byte("G28\n"), 0444); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := repair(root, mount, os.Geteuid(), os.Getegid(), plan); err != nil {
			t.Fatal(err)
		}
		info, err := root.Stat(path)
		if err != nil || info.Mode()&(os.ModePerm|os.ModeSetgid) != os.ModeSetgid|0775 {
			t.Fatalf("expected 2775 on shared G-code directory, got %v, %v", info, err)
		}
	}
	info, err := root.Stat(file)
	if err != nil || info.Mode().Perm() != 0444 {
		t.Fatalf("stock file permissions changed: %v, %v", info, err)
	}
	if data, err := root.ReadFile(file); err != nil || string(data) != "G28\n" {
		t.Fatalf("stock file changed: %q, %v", data, err)
	}
}
