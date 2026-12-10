// SPDX-License-Identifier: GPL-3.0-only

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode/utf16"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/udisk"
)

const (
	config          = "/etc/k2-unlocked/fw_env.config"
	configData      = "/dev/mmcblk0p2 0x0 0x20000\n/dev/mmcblk0p3 0x0 0x20000\n"
	rtcDevice       = "/sys/class/rtc/rtc0/device"
	rtc             = rtcDevice + "/flag"
	boardCompatible = "/proc/device-tree/compatible"
	rtcCompatible   = rtcDevice + "/of_node/compatible"
	rtcRegisters    = rtcDevice + "/of_node/reg"
	// Both stock K2 Plus and K2 Pro device trees set gpr_cur_pos to 6.
	// The sun6i RTC NVMEM exports eight 32-bit general-purpose data registers.
	rtcBankSize   = 32
	rtcFlagOffset = 6 * 4
	state         = ".k2-unlocked-minimal-trial"
	journal       = state + "/boot-intent.json"
)

var routeKeys = []string{"boot_fastboot", "k2_compat_load", "k2_compat_boot"}

type intent struct {
	Slot     string             `json:"slot"`
	Mode     string             `json:"mode"`
	StockRun bool               `json:"stock_run"`
	Device   string             `json:"device_sha256"`
	Baseline string             `json:"environment_sha256"`
	Armed    map[string]string  `json:"armed"`
	Restore  map[string]*string `json:"restore"`
}

func main() {
	root, err := udisk.Open(udisk.Mount, udisk.Device)
	if err == nil {
		defer root.Close()
		err = cleanup(root)
	}
	if err != nil {
		log.Fatal(err)
	}
}

func cleanup(root *os.Root) error {
	if _, err := root.Lstat(journal); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	lock, err := root.OpenFile(state+".lock", os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := private(lock, 0600, false); err != nil {
		return err
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return err
	}
	request, err := loadIntent(root)
	if err != nil || request == nil {
		return err
	}
	device, err := deviceIdentity()
	if err != nil {
		return err
	}
	done, err := reconcile(*request, device, readRTC, readEnvironment, writeRestore)
	if err != nil || !done {
		return err
	}
	dir, err := root.Open(state)
	if err != nil {
		return err
	}
	defer dir.Close()
	if err := root.Remove(journal); err != nil {
		return err
	}
	return dir.Sync()
}

func private(file *os.File, mode os.FileMode, directory bool) error {
	info, err := file.Stat()
	if err != nil {
		return err
	}
	stat := info.Sys().(*syscall.Stat_t)
	validType := info.Mode().IsRegular() && stat.Nlink == 1
	if directory {
		validType = info.IsDir()
	}
	if !validType || stat.Uid != 0 || info.Mode()&(os.ModePerm|os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != mode {
		return fmt.Errorf("unsafe boot cleanup state: %s", file.Name())
	}
	return nil
}

func loadIntent(root *os.Root) (*intent, error) {
	dir, err := root.OpenFile(state, syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	if err := private(dir, 0700, true); err != nil {
		return nil, err
	}
	file, err := root.OpenFile(journal, syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()
	if err := private(file, 0600, false); err != nil {
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(file, 16385))
	if err != nil {
		return nil, err
	}
	if len(data) > 16384 {
		return nil, errors.New("boot intent exceeds its size limit")
	}
	var request intent
	if err := json.Unmarshal(data, &request); err != nil {
		return nil, errors.New("invalid boot intent JSON")
	}
	return &request, nil
}

func deviceIdentity() (string, error) {
	info, err := os.Lstat(config)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&022 != 0 || info.Sys().(*syscall.Stat_t).Uid != 0 {
		return "", errors.New("unsafe boot environment configuration")
	}
	raw, err := os.ReadFile(config)
	if err != nil || string(raw) != configData {
		return "", errors.New("unexpected boot environment configuration")
	}
	for _, part := range []struct {
		number       uint64
		start, label string
	}{
		{2, "90112", "env"}, {3, "92160", "env-redund"},
	} {
		if err := verifyPartition(part.number, part.start, part.label); err != nil {
			return "", err
		}
	}
	raw, err = os.ReadFile("/sys/class/block/mmcblk0/device/cid")
	if err != nil {
		return "", err
	}
	cid := strings.ToLower(strings.TrimSpace(string(raw)))
	if len(cid) != 32 || strings.Trim(cid, "0123456789abcdef") != "" {
		return "", errors.New("invalid MMC identity")
	}
	return digest(map[string]string{"cid": cid, "configuration": configData}), nil
}

func verifyPartition(number uint64, start, label string) error {
	name := fmt.Sprintf("mmcblk0p%d", number)
	info, err := os.Lstat("/dev/" + name)
	if err != nil || info.Mode()&(os.ModeDevice|os.ModeCharDevice) != os.ModeDevice ||
		info.Sys().(*syscall.Stat_t).Rdev != (179<<8)|number {
		return fmt.Errorf("unexpected boot environment device %s", name)
	}
	for file, want := range map[string]string{"start": start, "size": "2048"} {
		raw, err := os.ReadFile(filepath.Join("/sys/class/block", name, file))
		if err != nil || strings.TrimSpace(string(raw)) != want {
			return fmt.Errorf("unexpected boot environment geometry for %s", name)
		}
	}
	raw, err := os.ReadFile(filepath.Join("/sys/class/block", name, "uevent"))
	if err != nil || !slices.Contains(strings.Split(string(raw), "\n"), "PARTNAME="+label) {
		return fmt.Errorf("unexpected boot environment partition name for %s", name)
	}
	return nil
}

func validIntent(r intent, device string) bool {
	if r.Mode != "developer" || !r.StockRun || (r.Slot != "A" && r.Slot != "B") ||
		device == "" || r.Device != device || len(r.Armed) != len(routeKeys) || len(r.Restore) != len(routeKeys) {
		return false
	}
	for _, key := range routeKeys {
		armed, present := r.Armed[key]
		restore, restorePresent := r.Restore[key]
		if !present || armed == "" || strings.ContainsAny(armed, "\r\n\x00") || !restorePresent {
			return false
		}
		if key == "boot_fastboot" {
			if restore == nil || *restore != "fastboot" {
				return false
			}
		} else if restore != nil {
			return false
		}
	}
	return true
}

func developerRoute(slot string) map[string]string {
	fallback, partition := "B", "6"
	if slot == "B" {
		fallback, partition = "A", "7"
	}
	return map[string]string{
		"boot_fastboot": "run k2_compat_load k2_compat_boot boot_normal",
		"k2_compat_load": "setenv boot_partition boot" + slot +
			"; setenv root_partition rootfs" + slot + "; setenv mmc_root /dev/mmcblk0p" +
			partition + "; run setargs_mmc",
		"k2_compat_boot": "setenv bootargs ${bootargs} k2_dev_origin=" + fallback,
	}
}

// Recognize earlier installer records so consumed requests remain recoverable.
func shellOperatorDeveloperRoute(slot string) map[string]string {
	fallback, partition := "B", "6"
	if slot == "B" {
		fallback, partition = "A", "7"
	}
	return map[string]string{
		"boot_fastboot": "run k2_compat_load k2_compat_boot",
		"k2_compat_load": "setenv boot_partition boot" + slot +
			" && setenv root_partition rootfs" + slot + " && setenv mmc_root /dev/mmcblk0p" +
			partition + " && run setargs_mmc",
		"k2_compat_boot": "setenv bootargs ${bootargs} k2_dev_origin=" + fallback + " && run boot_normal",
	}
}

func recognizedDeveloperRoute(r intent, original map[string]string) bool {
	if maps.Equal(r.Armed, developerRoute(r.Slot)) || maps.Equal(r.Armed, shellOperatorDeveloperRoute(r.Slot)) ||
		maps.Equal(r.Armed, legacyDeveloperRoute(r.Slot)) {
		return true
	}
	// The short-lived direct-root form embedded the original NAND template.
	template := original["setargs_nand"]
	if !strings.HasPrefix(template, "setenv bootargs ") {
		return false
	}
	arguments := []string{}
	for _, word := range strings.Fields(template) {
		if word != "rdinit=${rdinit}" {
			arguments = append(arguments, word)
		}
	}
	legacy := legacyDeveloperRoute(r.Slot)
	legacy["k2_compat_boot"] = strings.Replace(legacy["k2_compat_boot"],
		"setenv rdinit /init; run setargs_nand", strings.Join(arguments, " "), 1)
	return maps.Equal(r.Armed, legacy)
}

func legacyDeveloperRoute(slot string) map[string]string {
	fallback, partition := "B", "6"
	if slot == "B" {
		fallback, partition = "A", "7"
	}
	return map[string]string{
		"boot_fastboot":  "run k2_compat_load k2_compat_boot",
		"k2_compat_load": "sunxi_flash read 43000000 boot" + slot,
		"k2_compat_boot": "setenv nand_root /dev/mmcblk0p" + partition +
			"; setenv rootfstype ext4; setenv init /sbin/init; setenv rdinit /init; run setargs_nand; " +
			"setenv bootargs ${bootargs} rw rootwait k2_dev_origin=" + fallback + "; bootm 43000000",
	}
}

func expectedEnvironment(r intent, observed map[string]string) (map[string]string, error) {
	fallback := map[string]string{"A": "B", "B": "A"}[r.Slot]
	if observed["bootcmd"] != "run setargs_nand boot_normal" ||
		observed["boot_normal"] != "sunxi_flash read 43000000 ${boot_partition};bootm 43000000" ||
		observed["boot_partition"] != "boot"+fallback || observed["root_partition"] != "rootfs"+fallback {
		return nil, errors.New("persistent boot slot differs from saved intent")
	}
	original := maps.Clone(observed)
	for _, key := range routeKeys {
		if value := r.Restore[key]; value != nil {
			original[key] = *value
		} else {
			delete(original, key)
		}
	}
	armed := maps.Clone(original)
	maps.Copy(armed, r.Armed)
	if !recognizedDeveloperRoute(r, original) || digest(original) != r.Baseline ||
		(!maps.Equal(observed, original) && !maps.Equal(observed, armed)) {
		return nil, errors.New("boot environment differs from saved intent")
	}
	return original, nil
}

func reconcile(r intent, device string, flag func() (string, error), read func() (map[string]string, error), write func() error) (bool, error) {
	if !validIntent(r, device) {
		return false, errors.New("boot intent has no matching device-bound developer request")
	}
	value, err := flag()
	if err != nil || value != "0x0" {
		return false, err
	}
	observed, err := read()
	if err != nil {
		return false, err
	}
	expected, err := expectedEnvironment(r, observed)
	if err != nil {
		return false, err
	}
	if maps.Equal(observed, expected) {
		return true, nil
	}
	latest, err := read()
	if err != nil || !maps.Equal(latest, observed) {
		return false, errors.New("boot environment changed before cleanup")
	}
	value, err = flag()
	if err != nil || value != "0x0" {
		return false, errors.New("RTC request changed before cleanup")
	}
	if err := write(); err != nil {
		return false, err
	}
	latest, err = read()
	if err != nil || !maps.Equal(latest, expected) {
		return false, errors.New("boot environment readback differs after cleanup")
	}
	return true, nil
}

func readRTC() (string, error) {
	return readRTCFrom(os.ReadFile, os.ReadDir)
}

func readRTCFrom(read func(string) ([]byte, error), readDir func(string) ([]os.DirEntry, error)) (string, error) {
	raw, err := read(rtc)
	if err == nil {
		return strings.TrimSpace(string(raw)), nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if err := verifyRTCMapping(read); err != nil {
		return "", err
	}
	path, err := discoverRTCNVMEM(readDir)
	if err != nil {
		return "", err
	}
	raw, err = read(path)
	if err != nil {
		return "", err
	}
	if len(raw) != rtcBankSize {
		return "", errors.New("unexpected RTC NVMEM bank size")
	}
	// Read the verified flag word only. Other GP registers are not the
	// one-time boot request and may hold unrelated firmware state.
	value := binary.LittleEndian.Uint32(raw[rtcFlagOffset : rtcFlagOffset+4])
	return fmt.Sprintf("0x%x", value), nil
}

// NVMEM provider IDs are allocated globally, not per RTC device. Discover
// the unique provider only under the RTC parent whose mapping was verified.
func discoverRTCNVMEM(readDir func(string) ([]os.DirEntry, error)) (string, error) {
	entries, err := readDir(rtcDevice)
	if err != nil {
		return "", err
	}
	var provider string
	for _, entry := range entries {
		id, ok := strings.CutPrefix(entry.Name(), "nvmem")
		if !ok || id == "" || strings.Trim(id, "0123456789") != "" {
			continue
		}
		if !entry.IsDir() || provider != "" {
			return "", errors.New("ambiguous or invalid RTC NVMEM provider")
		}
		provider = entry.Name()
	}
	if provider == "" {
		return "", errors.New("RTC NVMEM provider is missing")
	}
	return filepath.Join(rtcDevice, provider, "nvmem"), nil
}

func compatibleWith(data []byte, value string) bool {
	return slices.Contains(strings.Split(string(data), "\x00"), value)
}

func verifyRTCMapping(read func(string) ([]byte, error)) error {
	board, err := read(boardCompatible)
	if err != nil {
		return err
	}
	plus := compatibleWith(board, "creality,k2plus")
	pro := compatibleWith(board, "creality,k2pro")
	if plus == pro || !compatibleWith(board, "allwinner,sun8i-t113s") {
		return errors.New("RTC NVMEM boot flag mapping is not qualified for this board")
	}
	device, err := read(rtcCompatible)
	if err != nil {
		return err
	}
	if !compatibleWith(device, "allwinner,sun20i-d1-rtc") || !compatibleWith(device, "allwinner,sun50i-r329-rtc") {
		return errors.New("RTC NVMEM boot flag mapping is not qualified for this RTC")
	}
	registers, err := read(rtcRegisters)
	if err != nil {
		return err
	}
	if len(registers) != 8 || binary.BigEndian.Uint32(registers[:4]) != 0x07090000 || binary.BigEndian.Uint32(registers[4:]) < 0x120 {
		return errors.New("RTC NVMEM boot flag mapping is not qualified for this register region")
	}
	return nil
}

func bootTool(tool string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, tool, append([]string{"-c", config}, args...)...).Output()
	if err != nil {
		return nil, fmt.Errorf("boot environment command %s failed: %w", filepath.Base(tool), err)
	}
	return out, nil
}

func readEnvironment() (map[string]string, error) {
	raw, err := bootTool("/usr/bin/fw_printenv")
	if err != nil {
		return nil, err
	}
	values := map[string]string{}
	for row := range strings.SplitSeq(strings.TrimSuffix(string(raw), "\n"), "\n") {
		name, value, ok := strings.Cut(row, "=")
		if _, duplicate := values[name]; duplicate || !ok || name == "" {
			return nil, errors.New("malformed or duplicate boot environment key")
		}
		values[name] = value
	}
	return values, nil
}

func writeRestore() error {
	script, err := os.CreateTemp("/run", "k2-boot-cleanup-")
	if err != nil {
		return err
	}
	defer os.Remove(script.Name())
	_, writeErr := io.WriteString(script, "boot_fastboot fastboot\nk2_compat_load\nk2_compat_boot\n")
	if err := errors.Join(writeErr, script.Close()); err != nil {
		return err
	}
	_, err = bootTool("/usr/bin/fw_setenv", "-s", script.Name())
	return err
}

// Match the installer's Python json.dumps(sort_keys=True) journal digest.
func digest(values map[string]string) string {
	var data strings.Builder
	data.WriteByte('{')
	for i, name := range slices.Sorted(maps.Keys(values)) {
		if i > 0 {
			data.WriteString(", ")
		}
		data.WriteString(pythonString(name))
		data.WriteString(": ")
		data.WriteString(pythonString(values[name]))
	}
	data.WriteByte('}')
	return fmt.Sprintf("%x", sha256.Sum256([]byte(data.String())))
}

func pythonString(value string) string {
	var jsonString bytes.Buffer
	encoder := json.NewEncoder(&jsonString)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(value)
	var ascii strings.Builder
	for _, char := range strings.TrimSuffix(jsonString.String(), "\n") {
		switch {
		case char < 127:
			ascii.WriteRune(char)
		case char <= 0xffff:
			fmt.Fprintf(&ascii, "\\u%04x", char)
		default:
			high, low := utf16.EncodeRune(char)
			fmt.Fprintf(&ascii, "\\u%04x\\u%04x", high, low)
		}
	}
	return ascii.String()
}
