package main

import (
	"errors"
	"fmt"
	"log"
	"os"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/bootfile"
)

func prepareConfiguredProfile(storage, dst *os.Root, profile, runtime string, persistent, wifi bool) error {
	var src *os.Root
	var err error
	if persistent {
		src, err = bootfile.OpenDir(storage, ".k2-unlocked/system/platform/network")
	} else {
		src, err = os.OpenRoot(profile)
	}
	if err != nil {
		return err
	}
	defer src.Close()
	var prepareRadio func(*os.Root) error
	if wifi {
		prepareRadio = func(staged *os.Root) error { return prepareWiFi(storage, staged, runtime, false) }
	}
	return prepareNetworkProfile(src, dst, runtime, persistent, prepareRadio)
}

// Complete preparation in a private workspace before replacing the live profile.
func prepareNetworkProfile(src, dst *os.Root, runtime string, private bool, wifi func(*os.Root) error) error {
	path, err := os.MkdirTemp(runtime, "network-profile-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(path)
	staged, err := os.OpenRoot(path)
	if err != nil {
		return err
	}
	defer staged.Close()
	if err := prepareInterfaces(src, staged, private); err != nil {
		return err
	}
	if wifi != nil {
		if err := wifi(staged); err != nil {
			_, priorErr := bootfile.Read(dst, "interfaces", 64<<10, false)
			if !errors.Is(priorErr, os.ErrNotExist) {
				return errors.Join(fmt.Errorf("Wi-Fi preparation failed; previous runtime network profile was kept: %w", err), priorErr)
			}
			log.Printf("Wi-Fi preparation unavailable; using the initial base profile: %v", err)
			return prepareInterfaces(src, dst, private)
		}
	}
	return publishNetworkProfile(staged, dst)
}

func publishNetworkProfile(staged, dst *os.Root) error {
	interfaces, err := bootfile.Read(staged, "interfaces", 64<<10, false)
	if err != nil {
		return err
	}
	wifi, err := bootfile.Read(staged, "wpa_supplicant.conf", 64<<10, false)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err == nil {
		if err := bootfile.Publish(dst, "wpa_supplicant.conf", wifi, 0600, true); err != nil {
			return err
		}
	}
	return bootfile.Publish(dst, "interfaces", interfaces, 0644, true)
}
