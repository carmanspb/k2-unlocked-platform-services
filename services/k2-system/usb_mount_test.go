package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestUSBVolumeCandidatesUseOnlyDeclaredDiskPartitions(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"sda1", "sda2", "sdb1", "sdaevil", "queue"} {
		path := filepath.Join(root, name)
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
		os.WriteFile(filepath.Join(path, "partition"), []byte("1\n"), 0600)
		os.WriteFile(filepath.Join(path, "dev"), []byte("8:1\n"), 0600)
	}
	volumes, err := volumeCandidates(root, "/dev/sda", "8:0")
	if err != nil {
		t.Fatal(err)
	}
	if len(volumes) != 3 || volumes[0].device != "/dev/sda" || volumes[1].device != "/dev/sda1" || volumes[2].device != "/dev/sda2" {
		t.Fatalf("unexpected candidates: %#v", volumes)
	}
}

func TestUSBMountRejectsSymlinksNonemptyTargetsAndWritableDirectories(t *testing.T) {
	root := t.TempDir()
	os.Chmod(root, 0700)
	os.Chmod(filepath.Dir(root), 0700)
	// Some sandbox runners map the host root UID. Only trust their tmp ancestor in this fixture.
	prepare := func(path string) error {
		return prepareUSBMountWith(path, func(directory string, ancestor bool) error {
			if ancestor && directory == filepath.Clean(os.TempDir()) {
				return nil
			}
			return safeUSBDirectory(directory, ancestor)
		})
	}
	path := filepath.Join(root, "usb")
	if err := prepare(path); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(path, "keep"), []byte("owner data"), 0600)
	if err := prepare(path); err == nil {
		t.Fatal("nonempty target accepted")
	}
	os.Remove(filepath.Join(path, "keep"))
	os.Remove(path)
	os.Symlink(root, path)
	if err := prepare(path); err == nil {
		t.Fatal("symlink accepted")
	}
	os.Remove(path)
	os.Mkdir(path, 0777)
	os.Chmod(path, 0777)
	if err := prepare(path); err == nil {
		t.Fatal("world-writable target accepted")
	}
	parent := filepath.Join(root, "redirect")
	os.Symlink(root, parent)
	if err := prepare(filepath.Join(parent, "never-created")); err == nil {
		t.Fatal("symlink parent accepted")
	}
	if _, err := os.Stat(filepath.Join(root, "never-created")); !os.IsNotExist(err) {
		t.Fatal("created a directory through a symlink")
	}
}

func TestUSBMountOptionsCannotExecuteFilesOrGrantApplicationWriteAccess(t *testing.T) {
	for _, fs := range []string{"vfat", "exfat"} {
		kind, options, ok := usbFilesystem(fs)
		if !ok || kind != fs {
			t.Fatal("supported filesystem rejected")
		}
		for _, required := range []string{"nodev", "nosuid", "noexec", "uid=0", "gid=0", "fmask=0133", "dmask=0022"} {
			if !strings.Contains(options, required) {
				t.Fatalf("missing %s", required)
			}
		}
	}
	for _, fs := range []string{"ext4", "swap", "ntfs", "", "vfat,exec"} {
		if _, _, ok := usbFilesystem(fs); ok {
			t.Fatalf("unexpected filesystem accepted: %s", fs)
		}
	}
}

func TestUSBEventsFilterActionsAndNeverUseDevicePathsAsCommands(t *testing.T) {
	for _, action := range []string{"add", "change", "remove"} {
		if !usbBlockEvent([]byte("ACTION=" + action + "\x00SUBSYSTEM=block\x00DEVTYPE=partition\x00DEVNAME=sda1\x00")) {
			t.Fatal("valid event rejected")
		}
	}
	for _, data := range []string{"ACTION=add\x00SUBSYSTEM=tty\x00DEVTYPE=partition\x00", "ACTION=bind\x00SUBSYSTEM=block\x00DEVTYPE=disk\x00", "SUBSYSTEM=block\x00ACTION=add\x00"} {
		if usbBlockEvent([]byte(data)) {
			t.Fatal("unrelated event accepted")
		}
	}
}

func TestUSBWatcherScansAtStartupAndRetriesAfterBusyOperation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	events := make(chan struct{}, 1)
	scans := make(chan struct{}, 4)
	done := make(chan struct{})
	attempts := 0
	go func() {
		runUSBWatcher(ctx, events, func(context.Context) bool { attempts++; scans <- struct{}{}; return attempts > 1 })
		close(done)
	}()
	for count := 0; count < 2; count++ {
		select {
		case <-scans:
		case <-time.After(2 * time.Second):
			t.Fatal("startup/busy retry missing")
		}
	}
	events <- struct{}{}
	select {
	case <-scans:
	case <-time.After(2 * time.Second):
		t.Fatal("hotplug scan missing")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("watcher did not stop")
	}
}

func TestUSBUeventSocketClosesOnCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	events, err := usbEvents(ctx)
	if err != nil {
		cancel()
		t.Skip("host does not permit a uevent socket")
	}
	cancel()
	select {
	case _, open := <-events:
		if open {
			t.Fatal("unexpected event")
		}
	case <-time.After(time.Second):
		t.Fatal("uevent read did not unblock")
	}
}

func TestUSBEjectionSuppressesAutomaticMountUntilDeviceRemoval(t *testing.T) {
	p := platform{usbEjectedID: "selected"}
	if err := p.refreshUSBDrive(context.Background(), &usbDrive{ID: "selected", sys: "/nonexistent-fixture"}); err != nil {
		t.Fatal("ejected drive was accessed", err)
	}
	if err := p.refreshUSBDrive(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if p.usbEjectedID != "" {
		t.Fatal("removal did not clear ejection state")
	}
}

func TestTimezoneGetReadsFreshImageUTCSeed(t *testing.T) {
	etc := t.TempDir()
	if err := os.WriteFile(filepath.Join(etc, "timezone"), []byte("Etc/UTC\n"), 0644); err != nil {
		t.Fatal(err)
	}
	p := platform{etc: etc}
	result, err := p.timezoneGet(context.Background())
	if err != nil || result.(map[string]string)["zone"] != "Etc/UTC" {
		t.Fatalf("fresh timezone response: %v %v", result, err)
	}
}

func TestUSBProbeRejectsRegularFilesAndSymlinksBeforeExternalCommands(t *testing.T) {
	path := filepath.Join(t.TempDir(), "not-a-device")
	if err := os.WriteFile(path, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if file, _, err := probeUSBVolume(context.Background(), usbVolume{path, "8:0"}); err == nil || file != nil {
		t.Fatal("regular file treated as USB device")
	}
	link := path + "-link"
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if file, _, err := probeUSBVolume(context.Background(), usbVolume{link, "8:0"}); err == nil || file != nil {
		t.Fatal("symlink treated as USB device")
	}
	if data, _ := os.ReadFile(path); string(data) != "keep" {
		t.Fatal("ordinary file changed")
	}
}
