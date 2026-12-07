// SPDX-License-Identifier: GPL-3.0-only

package main

import (
	"errors"
	"maps"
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
