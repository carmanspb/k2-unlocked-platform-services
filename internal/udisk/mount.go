// Package udisk verifies the writable persistent partition before K2 services use it.
package udisk

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"syscall"
)

const (
	Mount  = "/mnt/UDISK"
	Device = "/dev/mmcblk0p14"
)

func Open(mount, device string) (*os.Root, error) {
	source, err := os.Stat(device)
	if err != nil {
		return nil, err
	}
	if source.Mode()&(os.ModeDevice|os.ModeCharDevice) != os.ModeDevice {
		return nil, fmt.Errorf("%s is not a block device", device)
	}
	root, err := os.OpenRoot(mount)
	if err != nil {
		return nil, err
	}
	if err := verify(root, mount, source.Sys().(*syscall.Stat_t).Rdev); err != nil {
		root.Close()
		return nil, err
	}
	return root, nil
}

func verify(root *os.Root, mount string, device uint64) error {
	dir, err := root.Open(".")
	if err != nil {
		return err
	}
	defer dir.Close()
	info, err := dir.Stat()
	if err != nil {
		return err
	}
	if info.Sys().(*syscall.Stat_t).Dev != device {
		return fmt.Errorf("%s does not resolve to the expected block device", mount)
	}
	fdinfo, err := os.ReadFile(fmt.Sprintf("/proc/self/fdinfo/%d", dir.Fd()))
	if err != nil {
		return err
	}
	var mountID string
	for _, line := range strings.Split(string(fdinfo), "\n") {
		if value, ok := strings.CutPrefix(line, "mnt_id:"); ok {
			mountID = strings.TrimSpace(value)
		}
	}
	if mountID == "" {
		return fmt.Errorf("cannot determine the mount ID for %s", mount)
	}
	table, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return err
	}
	defer table.Close()
	return verifyMountInfo(table, mountID, mount)
}

func verifyMountInfo(table io.Reader, mountID, mount string) error {
	scanner := bufio.NewScanner(table)
	for scanner.Scan() {
		row := strings.Fields(scanner.Text())
		if len(row) < 10 || row[0] != mountID {
			continue
		}
		separator := slices.Index(row[6:], "-")
		if separator >= 0 {
			filesystem := separator + 7
			if len(row) == filesystem+3 && row[3] == "/" && row[4] == mount &&
				row[filesystem] == "ext4" && hasRW(row[5]) && hasRW(row[filesystem+2]) {
				return nil
			}
		}
		break
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	return fmt.Errorf("%s is not the expected writable ext4 mount", mount)
}

func hasRW(options string) bool {
	values := strings.Split(options, ",")
	return slices.Contains(values, "rw") && !slices.Contains(values, "ro")
}
