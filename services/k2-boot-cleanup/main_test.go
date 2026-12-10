// SPDX-License-Identifier: GPL-3.0-only

package main

import (
	"encoding/binary"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInstallerDigest(t *testing.T) {
	const want = "d0fa7c61b2cd54c67a8797bdf45c70f160b6abd84599b494741b6c8e06927377"
	if got := digest(map[string]string{"b": "é😀\x7f<&", "a": "\n"}); got != want {
		t.Fatalf("digest = %s, want %s", got, want)
	}
}

func TestReconcile(t *testing.T) {
	for _, test := range []struct {
		name, flag                                                   string
		recovered, badIdentity, foreign, race, badReadback, badWrite bool
		done, fails                                                  bool
		writes                                                       int
	}{
		{name: "consumed", flag: "0x0", done: true, writes: 1},
		{name: "already restored", flag: "0x0", recovered: true, done: true},
		{name: "pending", flag: "0x1"},
		{name: "other device", flag: "0x0", badIdentity: true, fails: true},
		{name: "foreign route", flag: "0x0", foreign: true, fails: true},
		{name: "concurrent change", flag: "0x0", race: true, fails: true},
		{name: "bad readback", flag: "0x0", badReadback: true, fails: true, writes: 1},
		{name: "failed write", flag: "0x0", badWrite: true, fails: true, writes: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			for _, slot := range []string{"A", "B"} {
				testReconcile(t, slot, test.flag, test.recovered, test.badIdentity, test.foreign,
					test.race, test.badReadback, test.badWrite, test.done, test.fails, test.writes)
			}
		})
	}
}

func testReconcile(t *testing.T, slot, flag string, recovered, badIdentity, foreign, race, badReadback, badWrite, done, fails bool, wantWrites int) {
	t.Helper()
	fallback := map[string]string{"A": "B", "B": "A"}[slot]
	fastboot := "fastboot"
	original := map[string]string{
		"bootcmd":        "run setargs_nand boot_normal",
		"boot_normal":    "sunxi_flash read 43000000 ${boot_partition};bootm 43000000",
		"boot_partition": "boot" + fallback, "root_partition": "rootfs" + fallback,
		"boot_fastboot": fastboot, "protected": "keep",
	}
	request := intent{
		Slot: slot, Mode: "developer", StockRun: true, Device: "device", Baseline: digest(original),
		Armed:   developerRoute(slot),
		Restore: map[string]*string{"boot_fastboot": &fastboot, "k2_compat_load": nil, "k2_compat_boot": nil},
	}
	observed := maps.Clone(original)
	if !recovered {
		maps.Copy(observed, request.Armed)
	}
	if foreign {
		observed["k2_compat_boot"] = "another route"
	}
	device := "device"
	if badIdentity {
		device = "another device"
	}
	reads, writes := 0, 0
	read := func() (map[string]string, error) {
		reads++
		if race && reads == 2 {
			observed["protected"] = "changed"
		}
		return maps.Clone(observed), nil
	}
	write := func() error {
		writes++
		if badWrite {
			return errors.New("fixture write failure")
		}
		if !badReadback {
			observed = maps.Clone(original)
		}
		return nil
	}
	got, err := reconcile(request, device, func() (string, error) { return flag, nil }, read, write)
	if got != done || (err != nil) != fails || writes != wantWrites {
		t.Fatalf("slot %s: done=%v err=%v writes=%d", slot, got, err, writes)
	}
}

func TestRecognizedDeveloperRoutes(t *testing.T) {
	for _, slot := range []string{"A", "B"} {
		fallback := map[string]string{"A": "B", "B": "A"}[slot]
		fastboot := "fastboot"
		original := map[string]string{
			"bootcmd": "run setargs_nand boot_normal", "boot_normal": "sunxi_flash read 43000000 ${boot_partition};bootm 43000000",
			"boot_partition": "boot" + fallback, "root_partition": "rootfs" + fallback, "boot_fastboot": fastboot,
			"setargs_nand": "setenv bootargs root=${nand_root} init=${init} rdinit=${rdinit}",
		}
		direct := legacyDeveloperRoute(slot)
		direct["k2_compat_boot"] = strings.Replace(direct["k2_compat_boot"],
			"setenv rdinit /init; run setargs_nand", "setenv bootargs root=${nand_root} init=${init}", 1)
		for _, route := range []map[string]string{developerRoute(slot), shellOperatorDeveloperRoute(slot), legacyDeveloperRoute(slot), direct} {
			request := intent{Slot: slot, Mode: "developer", StockRun: true, Device: "device", Baseline: digest(original),
				Armed: route, Restore: map[string]*string{"boot_fastboot": &fastboot, "k2_compat_load": nil, "k2_compat_boot": nil}}
			observed := maps.Clone(original)
			maps.Copy(observed, route)
			got, err := expectedEnvironment(request, observed)
			if err != nil || !maps.Equal(got, original) || !validIntent(request, "device") {
				t.Fatalf("slot %s: known handler rejected: %v", slot, err)
			}
			request.Armed = maps.Clone(route)
			request.Armed["k2_compat_boot"] += "; saveenv"
			maps.Copy(observed, request.Armed)
			if _, err := expectedEnvironment(request, observed); err == nil {
				t.Fatal("accepted modified handler even though it matched the saved intent")
			}
		}
	}
}

const rtcNVMEM = rtcDevice + "/nvmem3/nvmem"

func fixtureRTC(board string) map[string][]byte {
	registers := make([]byte, 8)
	binary.BigEndian.PutUint32(registers, 0x07090000)
	binary.BigEndian.PutUint32(registers[4:], 0x400)
	return map[string][]byte{
		boardCompatible: []byte(board + "\x00allwinner,sun8i-t113s\x00"),
		rtcCompatible:   []byte("allwinner,sun20i-d1-rtc\x00allwinner,sun50i-r329-rtc\x00"),
		rtcRegisters:    registers,
		rtcNVMEM:        make([]byte, rtcBankSize),
	}
}

func TestRTCReadMapping(t *testing.T) {
	for _, test := range []struct {
		name   string
		mutate func(map[string][]byte)
		want   string
		fail   bool
	}{
		{name: "clear", want: "0x0"},
		{name: "armed", mutate: func(f map[string][]byte) { binary.LittleEndian.PutUint32(f[rtcNVMEM][rtcFlagOffset:], 0x5f) }, want: "0x5f"},
		{name: "other flag bits", mutate: func(f map[string][]byte) { binary.LittleEndian.PutUint32(f[rtcNVMEM][rtcFlagOffset:], 0x10000) }, want: "0x10000"},
		{name: "unrelated registers", mutate: func(f map[string][]byte) { f[rtcNVMEM][rtcFlagOffset-1] = 0x5f; f[rtcNVMEM][rtcFlagOffset+4] = 0x5f }, want: "0x0"},
		{name: "short bank", mutate: func(f map[string][]byte) { f[rtcNVMEM] = make([]byte, 28) }, fail: true},
		{name: "large bank", mutate: func(f map[string][]byte) { f[rtcNVMEM] = make([]byte, 36) }, fail: true},
		{name: "missing bank", mutate: func(f map[string][]byte) { delete(f, rtcNVMEM) }, fail: true},
		{name: "wrong board", mutate: func(f map[string][]byte) {
			f[boardCompatible] = []byte("creality,unknown\x00allwinner,sun8i-t113s\x00")
		}, fail: true},
		{name: "ambiguous board", mutate: func(f map[string][]byte) {
			f[boardCompatible] = []byte("creality,k2plus\x00creality,k2pro\x00allwinner,sun8i-t113s\x00")
		}, fail: true},
		{name: "wrong SoC", mutate: func(f map[string][]byte) { f[boardCompatible] = []byte("creality,k2pro\x00other,soc\x00") }, fail: true},
		{name: "wrong RTC", mutate: func(f map[string][]byte) { f[rtcCompatible] = []byte("other,rtc\x00") }, fail: true},
		{name: "wrong region", mutate: func(f map[string][]byte) { f[rtcRegisters][3] = 1 }, fail: true},
		{name: "short region", mutate: func(f map[string][]byte) { f[rtcRegisters] = []byte{1} }, fail: true},
	} {
		for _, board := range []string{"creality,k2plus", "creality,k2pro"} {
			t.Run(test.name+"/"+board, func(t *testing.T) {
				f := fixtureRTC(board)
				dir := t.TempDir()
				if err := os.Mkdir(filepath.Join(dir, "nvmem3"), 0755); err != nil {
					t.Fatal(err)
				}
				if test.mutate != nil {
					test.mutate(f)
				}
				got, err := readRTCFrom(func(path string) ([]byte, error) {
					raw, ok := f[path]
					if !ok {
						return nil, os.ErrNotExist
					}
					return raw, nil
				}, func(path string) ([]os.DirEntry, error) {
					if path != rtcDevice {
						t.Fatalf("unexpected provider parent %q", path)
					}
					return os.ReadDir(dir)
				})
				if got != test.want || (err != nil) != test.fail {
					t.Fatalf("flag=%q err=%v", got, err)
				}
			})
		}
	}
}

func TestRTCLegacyTakesPrecedence(t *testing.T) {
	for _, test := range []struct {
		name, flag string
		err        error
	}{
		{name: "legacy clear", flag: "0x0"},
		{name: "legacy active", flag: "0x5f"},
		{name: "legacy access denied", err: os.ErrPermission},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := readRTCFrom(func(path string) ([]byte, error) {
				if path != rtc {
					t.Fatalf("unexpected NVMEM fallback to %q", path)
				}
				return []byte(test.flag + "\n"), test.err
			}, func(string) ([]os.DirEntry, error) {
				t.Fatal("unexpected NVMEM provider discovery with legacy attribute")
				return nil, nil
			})
			if got != test.flag || !errors.Is(err, test.err) {
				t.Fatalf("flag=%q err=%v", got, err)
			}
		})
	}
}

func TestDiscoverRTCNVMEM(t *testing.T) {
	for _, test := range []struct {
		name string
		dirs []string
		link bool
		want string
		fail bool
	}{
		{name: "index zero", dirs: []string{"nvmem0"}, want: rtcDevice + "/nvmem0/nvmem"},
		{name: "nonzero index", dirs: []string{"nvmem12", "of_node", "rtc", "nvmem-invalid"}, want: rtcDevice + "/nvmem12/nvmem"},
		{name: "missing", dirs: []string{"of_node", "rtc"}, fail: true},
		{name: "ambiguous", dirs: []string{"nvmem0", "nvmem1"}, fail: true},
		{name: "symlink", dirs: []string{"other"}, link: true, fail: true},
		{name: "directory and symlink", dirs: []string{"nvmem3", "other"}, link: true, fail: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			for _, name := range test.dirs {
				if err := os.Mkdir(filepath.Join(dir, name), 0755); err != nil {
					t.Fatal(err)
				}
			}
			if test.link {
				if err := os.Symlink("other", filepath.Join(dir, "nvmem2")); err != nil {
					t.Fatal(err)
				}
			}
			got, err := discoverRTCNVMEM(func(path string) ([]os.DirEntry, error) {
				if path != rtcDevice {
					t.Fatalf("unexpected provider parent %q", path)
				}
				return os.ReadDir(dir)
			})
			if got != test.want || (err != nil) != test.fail {
				t.Fatalf("provider=%q error=%v", got, err)
			}
		})
	}
}

func TestDiscoverRTCNVMEMReadError(t *testing.T) {
	got, err := discoverRTCNVMEM(func(string) ([]os.DirEntry, error) { return nil, os.ErrPermission })
	if got != "" || !errors.Is(err, os.ErrPermission) {
		t.Fatalf("provider=%q error=%v", got, err)
	}
}

// These literals match the Platform installer's emitted handlers, independently
// of the cleanup service's route constructors.
func TestCurrentInstallerHandlerContract(t *testing.T) {
	fixtures := map[string]map[string]string{
		"A": {
			"boot_fastboot":  "run k2_compat_load k2_compat_boot boot_normal",
			"k2_compat_load": "setenv boot_partition bootA; setenv root_partition rootfsA; setenv mmc_root /dev/mmcblk0p6; run setargs_mmc",
			"k2_compat_boot": "setenv bootargs ${bootargs} k2_dev_origin=B",
		},
		"B": {
			"boot_fastboot":  "run k2_compat_load k2_compat_boot boot_normal",
			"k2_compat_load": "setenv boot_partition bootB; setenv root_partition rootfsB; setenv mmc_root /dev/mmcblk0p7; run setargs_mmc",
			"k2_compat_boot": "setenv bootargs ${bootargs} k2_dev_origin=A",
		},
	}
	for slot, route := range fixtures {
		t.Run(slot, func(t *testing.T) {
			fallback := map[string]string{"A": "B", "B": "A"}[slot]
			fastboot := "fastboot"
			original := map[string]string{
				"bootcmd":        "run setargs_nand boot_normal",
				"boot_normal":    "sunxi_flash read 43000000 ${boot_partition};bootm 43000000",
				"boot_partition": "boot" + fallback, "root_partition": "rootfs" + fallback,
				"boot_fastboot": fastboot,
			}
			request := intent{Slot: slot, Mode: "developer", StockRun: true, Device: "device",
				Baseline: digest(original), Armed: route,
				Restore: map[string]*string{"boot_fastboot": &fastboot, "k2_compat_load": nil, "k2_compat_boot": nil}}
			observed := maps.Clone(original)
			maps.Copy(observed, route)
			got, err := expectedEnvironment(request, observed)
			if err != nil || !maps.Equal(got, original) {
				t.Fatalf("current installer cleanup rejected: %v", err)
			}
		})
	}
}
