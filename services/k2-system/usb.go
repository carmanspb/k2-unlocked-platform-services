package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
)

type usbDrive struct {
	ID      string `json:"id"`
	Device  string `json:"device"`
	Bytes   int64  `json:"bytes"`
	Mounted bool   `json:"mounted"`
	sys     string
	rdev    uint64
}

var usbDiskName = regexp.MustCompile(`^sd[a-z]{1,3}$`)
var exportName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ._()-]{0,126}$`)

func devID(dev uint64) string {
	major := (dev>>8)&0xfff | (dev>>32)&0xfffff000
	minor := dev&0xff | (dev>>12)&0xffffff00
	return fmt.Sprintf("%d:%d", major, minor)
}

func usbDevice(path string) (uint64, error) {
	file, err := os.Lstat(path)
	if err != nil {
		return 0, err
	}
	if file.Mode()&(os.ModeDevice|os.ModeCharDevice) != os.ModeDevice {
		return 0, errors.New("USB path is not a block device")
	}
	return file.Sys().(*syscall.Stat_t).Rdev, nil
}

func (p *platform) drive() (*usbDrive, error) {
	entries, err := os.ReadDir("/sys/block")
	if err != nil {
		return nil, err
	}
	var drive *usbDrive
	for _, entry := range entries {
		name := entry.Name()
		if !usbDiskName.MatchString(name) {
			continue
		}
		sys, err := filepath.EvalSymlinks(filepath.Join("/sys/block", name))
		if err != nil || !strings.Contains(sys, "/usb") {
			continue
		}
		read := func(base string) string {
			data, _ := os.ReadFile(filepath.Join(sys, base))
			return strings.TrimSpace(string(data))
		}
		if read("removable") != "1" {
			continue
		}
		device := filepath.Join("/dev", name)
		rdev, err := usbDevice(device)
		if err != nil || devID(rdev) != read("dev") {
			continue
		}
		sectors, err := strconv.ParseInt(read("size"), 10, 64)
		if err != nil || sectors < 1 || sectors > 1<<42 {
			continue
		}
		if drive != nil {
			return nil, operationError{"ambiguous_drive", "More than one USB drive is connected. Leave one drive connected and try again."}
		}
		seq := read("diskseq")
		sysInfo, err := os.Stat(sys)
		if err != nil {
			return nil, err
		}
		identity := fmt.Sprintf("%s/%s/%d/%d/%d", sys, seq, sysInfo.Sys().(*syscall.Stat_t).Ino, rdev, sectors)
		digest := sha256.Sum256([]byte(identity))
		drive = &usbDrive{ID: hex.EncodeToString(digest[:16]), Device: device, Bytes: sectors * 512, sys: sys, rdev: rdev}
	}
	if drive == nil {
		return nil, nil
	}
	mounts, err := drive.mounts()
	if err != nil {
		return nil, err
	}
	for _, mount := range mounts {
		if mount.path == p.usbMount {
			drive.Mounted = true
		}
	}
	return drive, nil
}

type usbMount struct{ path, device string }

func (d *usbDrive) mounts() ([]usbMount, error) {
	entries, err := os.ReadDir(d.sys)
	if err != nil {
		return nil, err
	}
	devices := map[string]bool{devID(d.rdev): true}
	for _, entry := range entries {
		path := filepath.Join(d.sys, entry.Name())
		if _, err := os.Stat(filepath.Join(path, "partition")); err == nil {
			data, err := os.ReadFile(filepath.Join(path, "dev"))
			if err != nil {
				return nil, err
			}
			devices[strings.TrimSpace(string(data))] = true
		}
	}
	table, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return nil, err
	}
	defer table.Close()
	var mounts []usbMount
	scanner := bufio.NewScanner(table)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) > 5 && devices[fields[2]] {
			mounts = append(mounts, usbMount{fields[4], fields[2]})
		}
	}
	return mounts, scanner.Err()
}

func (p *platform) usbGet(context.Context) (any, error) {
	drive, err := p.drive()
	return map[string]any{"drive": drive}, err
}

func (p *platform) selectedDrive(id string) (*usbDrive, error) {
	drive, err := p.drive()
	if err != nil {
		return nil, err
	}
	if drive == nil || drive.ID != id {
		return nil, operationError{"drive_changed", "The USB drive changed. Select it again."}
	}
	return drive, nil
}

func (p *platform) eject(drive *usbDrive) error {
	mounts, err := drive.mounts()
	if err != nil {
		return err
	}
	if len(mounts) == 0 {
		return nil
	}
	if len(mounts) != 1 || mounts[0].path != p.usbMount {
		return operationError{"drive_in_use", "The USB drive is in use by another application. Stop using its files before trying again."}
	}
	mount := mounts[0]
	info, err := os.Stat(p.usbMount)
	if err != nil || devID(info.Sys().(*syscall.Stat_t).Dev) != mount.device {
		return errors.New("USB mount changed during verification")
	}
	if p.usbUsedByPrinter(mount.device) {
		return operationError{"drive_in_use", "The printer is using files on this USB drive. Stop using them before ejecting or formatting it."}
	}
	return syscall.Unmount(p.usbMount, 0)
}

func (p *platform) usbUsedByPrinter(device string) bool {
	for _, path := range []string{"printer_data/gcodes", "printer_data/timelapse", ".k2-unlocked/printer_data/logs"} {
		tree := filepath.Join(p.mount, path)
		if info, err := os.Stat(tree); err == nil && devID(info.Sys().(*syscall.Stat_t).Dev) == device {
			return true
		}
	}
	return false
}

func (p *platform) usbEject(_ context.Context, input struct{ ID string }) (any, error) {
	drive, err := p.selectedDrive(input.ID)
	if err != nil {
		return nil, err
	}
	if err := p.eject(drive); err != nil {
		return nil, err
	}
	p.usbEjectedID = drive.ID
	p.usbMountedID, p.usbMountedDev = "", ""
	return map[string]bool{"ejected": true}, nil
}

func (p *platform) usbFormat(ctx context.Context, input struct {
	ID      string
	Confirm bool
}) (any, error) {
	if !input.Confirm {
		return nil, operationError{"confirmation_required", "Confirm that you want to erase the USB drive before formatting it."}
	}
	drive, err := p.selectedDrive(input.ID)
	if err != nil {
		return nil, err
	}
	if drive.Bytes < 256_000_000 || drive.Bytes > 2_000_000_000_000 {
		return nil, operationError{"unsupported_drive", "This USB drive cannot be formatted as FAT32. Use a drive from 256 MB to 2 TB."}
	}
	if err := p.eject(drive); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(drive.Device, os.O_RDWR|os.O_EXCL|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	stat, err := file.Stat()
	if err != nil || stat.Mode()&(os.ModeDevice|os.ModeCharDevice) != os.ModeDevice ||
		stat.Sys().(*syscall.Stat_t).Rdev != drive.rdev {
		return nil, errors.New("USB block node changed before formatting")
	}
	if _, err := p.selectedDrive(input.ID); err != nil {
		return nil, err
	}
	format := exec.CommandContext(ctx, "mkfs.fat", "-F", "32", "-I", "-n", "K2FILES", "/proc/self/fd/3")
	format.ExtraFiles = []*os.File{file}
	if err := format.Run(); err != nil {
		return nil, err
	}
	if err := file.Close(); err != nil {
		return nil, err
	}
	p.usbEjectedID = ""
	p.usbMountedID, p.usbMountedDev = "", ""
	if err := p.mountDrive(ctx, drive); err != nil {
		return nil, operationError{"mount_failed", "The USB drive was formatted, but could not be mounted. Reconnect it and try again. Do not format it again."}
	}
	return map[string]bool{"formatted": true}, nil
}

func (p *platform) exportSource(ctx context.Context, kind, name string) (*http.Response, error) {
	switch kind {
	case "logs", "timelapse":
	default:
		return nil, operationError{"invalid_params", "Choose logs or a timelapse to export."}
	}
	if !exportName.MatchString(name) {
		return nil, operationError{"invalid_params", "Choose a supported file to export."}
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(p.moonraker, "/")+
		"/server/files/"+kind+"/"+url.PathEscape(name), nil)
	if err != nil {
		return nil, err
	}
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, operationError{"file_unavailable", "The selected file is no longer available. Refresh the file list and try again."}
	}
	return resp, nil
}

func (p *platform) usbExport(ctx context.Context, input struct{ ID, Kind, Name string }) (any, error) {
	drive, err := p.selectedDrive(input.ID)
	if err != nil {
		return nil, err
	}
	if !drive.Mounted {
		return nil, operationError{"drive_unmounted", "Mount the USB drive before exporting files."}
	}
	dest, err := os.OpenRoot(p.usbMount)
	if err != nil {
		return nil, err
	}
	defer dest.Close()
	opened, err := dest.Stat(".")
	if err != nil {
		return nil, err
	}
	check := func() error {
		verified, err := p.selectedDrive(input.ID)
		if err != nil {
			return err
		}
		mounted, err := os.Stat(p.usbMount)
		if err != nil || !verified.Mounted || !os.SameFile(opened, mounted) {
			return errors.New("USB mount changed while exporting")
		}
		mounts, err := verified.mounts()
		if err != nil {
			return err
		}
		for _, mount := range mounts {
			if mount.path == p.usbMount && mount.device == devID(opened.Sys().(*syscall.Stat_t).Dev) {
				return nil
			}
		}
		return errors.New("USB destination did not match the verified drive")
	}
	if err := check(); err != nil {
		return nil, err
	}
	resp, err := p.exportSource(ctx, input.Kind, input.Name)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	const limit = 512 << 20
	if resp.ContentLength > limit {
		return nil, operationError{"file_too_large", "The file is too large to export. The limit is 512 MiB."}
	}
	pending := "K2-" + rand.Text() + ".part"
	file, err := dest.OpenFile(pending, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
	if err != nil {
		return nil, err
	}
	defer dest.Remove(pending)
	buffer := make([]byte, 256<<10)
	var total int64
	for {
		n, readErr := resp.Body.Read(buffer)
		if total+int64(n) > limit {
			file.Close()
			return nil, operationError{"file_too_large", "The file is too large to export. The limit is 512 MiB."}
		}
		if n > 0 {
			if _, err := file.Write(buffer[:n]); err != nil {
				file.Close()
				return nil, err
			}
			total += int64(n)
			if total >= 4<<20 && (total-int64(n))/(4<<20) != total/(4<<20) {
				if err := check(); err != nil {
					file.Close()
					return nil, err
				}
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			file.Close()
			return nil, readErr
		}
	}
	if err := errors.Join(file.Sync(), file.Close()); err != nil {
		return nil, err
	}
	if err := check(); err != nil {
		return nil, err
	}
	// Use a unique destination since FAT32 has no hard links and a normal
	// rename can replace a pre-existing file.
	final := "K2-" + rand.Text() + "-" + input.Name
	if err := dest.Rename(pending, final); err != nil {
		return nil, err
	}
	dir, err := dest.Open(".")
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	if err := errors.Join(dir.Sync(), check()); err != nil {
		return nil, err
	}
	return map[string]any{"name": final, "bytes": total}, nil
}
