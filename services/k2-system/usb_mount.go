package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
)

type usbVolume struct{ device, number string }

func volumeCandidates(sys, device, number string) ([]usbVolume, error) {
	entries, err := os.ReadDir(sys)
	if err != nil {
		return nil, err
	}
	volumes := []usbVolume{{device, number}}
	base := filepath.Base(device)
	for _, entry := range entries {
		name := entry.Name()
		suffix := strings.TrimPrefix(name, base)
		if suffix == name || suffix == "" || strings.Trim(suffix, "0123456789") != "" {
			continue
		}
		part := filepath.Join(sys, name)
		if _, err := os.Stat(filepath.Join(part, "partition")); err != nil {
			continue
		}
		data, err := os.ReadFile(filepath.Join(part, "dev"))
		if err != nil {
			return nil, err
		}
		volumes = append(volumes, usbVolume{filepath.Join(filepath.Dir(device), name), strings.TrimSpace(string(data))})
	}
	sort.Slice(volumes[1:], func(i, j int) bool { return volumes[i+1].device < volumes[j+1].device })
	return volumes, nil
}

func usbFilesystem(value string) (string, string, bool) {
	options := "rw,nodev,nosuid,noexec,uid=0,gid=0,fmask=0133,dmask=0022"
	switch value {
	case "vfat":
		return "vfat", options + ",utf8=1", true
	case "exfat":
		return "exfat", options, true
	default:
		return "", "", false
	}
}

func probeUSBVolume(ctx context.Context, volume usbVolume) (*os.File, string, error) {
	file, err := os.OpenFile(volume.device, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, "", err
	}
	info, err := file.Stat()
	if err != nil || info.Mode()&(os.ModeDevice|os.ModeCharDevice) != os.ModeDevice ||
		devID(info.Sys().(*syscall.Stat_t).Rdev) != volume.number {
		file.Close()
		return nil, "", errors.New("USB volume identity changed")
	}
	command := exec.CommandContext(ctx, "blkid", "-p", "-s", "TYPE", "-o", "value", "/proc/self/fd/3")
	command.ExtraFiles = []*os.File{file}
	data, err := command.Output()
	kind := strings.TrimSpace(string(data))
	if _, _, supported := usbFilesystem(kind); err != nil || !supported {
		file.Close()
		if ctx.Err() != nil {
			return nil, "", ctx.Err()
		}
		return nil, "", nil
	}
	return file, kind, nil
}

func selectUSBVolume(ctx context.Context, volumes []usbVolume) (*os.File, string, error) {
	var selected *os.File
	var kind string
	for index, volume := range volumes {
		file, current, err := probeUSBVolume(ctx, volume)
		if err != nil {
			if selected != nil {
				selected.Close()
			}
			return nil, "", err
		}
		if file == nil {
			continue
		}
		if index == 0 {
			return file, current, nil
		} // Whole-disk FAT/exFAT also covers formatted superfloppies.
		if selected != nil {
			selected.Close()
			file.Close()
			return nil, "", operationError{"ambiguous_volume", "This USB drive has more than one supported partition. Use a drive with a single FAT32 or exFAT partition."}
		}
		selected, kind = file, current
	}
	if selected == nil {
		return nil, "", operationError{"unsupported_filesystem", "This USB drive needs a FAT32 or exFAT filesystem. Formatting erases its files."}
	}
	return selected, kind, nil
}

func managedMount(path string) (string, error) {
	table, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(string(table), "\n") {
		fields := strings.Fields(line)
		if len(fields) > 5 && fields[4] == path {
			return fields[2], nil
		}
	}
	return "", nil
}

func safeUSBDirectory(path string, ancestor bool) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	owner := info.Sys().(*syscall.Stat_t).Uid
	writable := info.Mode().Perm()&0022 != 0
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || (owner != 0 && owner != uint32(os.Geteuid())) ||
		(writable && !(ancestor && info.Mode()&os.ModeSticky != 0)) {
		return errors.New("unsafe managed USB mount directory")
	}
	return nil
}

func prepareUSBMount(path string) error {
	return prepareUSBMountWith(path, safeUSBDirectory)
}

func prepareUSBMountWith(path string, check func(string, bool) error) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || path == "/" {
		return errors.New("invalid managed USB mount point")
	}
	for directory := filepath.Dir(path); directory != "/"; directory = filepath.Dir(directory) {
		if err := check(directory, true); err != nil {
			return err
		}
	}
	if err := os.Mkdir(path, 0755); err != nil && !os.IsExist(err) {
		return err
	}
	if err := check(path, false); err != nil {
		return err
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return err
	}
	if len(entries) != 0 {
		return operationError{"drive_in_use", "The USB mount folder contains files. Ask for support before mounting this drive."}
	}
	return nil
}

func (p *platform) mountDrive(ctx context.Context, drive *usbDrive) error {
	mounts, err := drive.mounts()
	if err != nil {
		return err
	}
	if len(mounts) == 1 && mounts[0].path == p.usbMount {
		p.usbMountedID, p.usbMountedDev = drive.ID, mounts[0].device
		return nil
	}
	if len(mounts) != 0 {
		return operationError{"drive_in_use", "The USB drive is in use by another application. Stop using its files before trying again."}
	}
	occupied, err := managedMount(p.usbMount)
	if err != nil {
		return err
	}
	if occupied != "" {
		return operationError{"drive_in_use", "Another drive is using the USB mount folder. Eject it before trying again."}
	}
	if err := prepareUSBMount(p.usbMount); err != nil {
		return err
	}
	volumes, err := volumeCandidates(drive.sys, drive.Device, devID(drive.rdev))
	if err != nil {
		return err
	}
	file, kind, err := selectUSBVolume(ctx, volumes)
	if err != nil {
		return err
	}
	defer file.Close()
	if _, err := p.selectedDrive(drive.ID); err != nil {
		return err
	}
	fs, options, _ := usbFilesystem(kind)
	command := exec.CommandContext(ctx, "mount", "--no-canonicalize", "-t", fs, "-o", options, "/proc/self/fd/3", p.usbMount)
	command.ExtraFiles = []*os.File{file}
	if err := command.Run(); err != nil {
		return err
	}
	info, err := file.Stat()
	if err != nil {
		return err
	}
	p.usbMountedID, p.usbMountedDev = drive.ID, devID(info.Sys().(*syscall.Stat_t).Rdev)
	return nil
}

func (p *platform) usbMountSelected(ctx context.Context, input struct{ ID string }) (any, error) {
	drive, err := p.selectedDrive(input.ID)
	if err != nil {
		return nil, err
	}
	if err := p.mountDrive(ctx, drive); err != nil {
		return nil, err
	}
	p.usbEjectedID = ""
	return map[string]bool{"mounted": true}, nil
}

func (p *platform) retireUSBMount() error {
	number, err := managedMount(p.usbMount)
	if err != nil {
		return err
	}
	if number != "" && number == p.usbMountedDev {
		if p.usbUsedByPrinter(number) {
			return operationError{"drive_in_use", "The printer was using files on the disconnected USB drive. Reconnect the drive."}
		}
		if err := syscall.Unmount(p.usbMount, 0); err != nil {
			return err
		}
	}
	p.usbMountedID, p.usbMountedDev = "", ""
	return nil
}

func (p *platform) refreshUSB(ctx context.Context) error {
	drive, err := p.drive()
	if err != nil {
		return err
	}
	return p.refreshUSBDrive(ctx, drive)
}

func (p *platform) refreshUSBDrive(ctx context.Context, drive *usbDrive) error {
	if p.usbMountedID != "" && (drive == nil || drive.ID != p.usbMountedID) {
		if err := p.retireUSBMount(); err != nil {
			return err
		}
	}
	if drive == nil {
		p.usbEjectedID = ""
		return nil
	}
	if drive.ID == p.usbEjectedID {
		return nil
	}
	if err := p.mountDrive(ctx, drive); err != nil {
		return fmt.Errorf("USB mount unavailable: %w", err)
	}
	return nil
}
