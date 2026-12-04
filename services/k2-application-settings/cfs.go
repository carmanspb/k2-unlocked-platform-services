package main

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"strings"
	"syscall"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/bootfile"
)

const (
	crealityBoxDir  = "creality/userdata/box"
	klipperStateDir = ".k2-unlocked/printer_data/state"
	boxStateFile    = "filament_box.json"
)

type stockSlot struct {
	ID       string `json:"materialId"`
	Material string `json:"materialType"`
	Color    string
	Brand    string
	Name     string
}

type slotProfile struct {
	Material string `json:"material"`
	Color    string `json:"color"`
	Brand    string `json:"brand"`
	Name     string `json:"name"`
}

func convertCFSProfiles(data []byte) (map[string]slotProfile, error) {
	var stock struct {
		Material struct {
			Info []struct {
				UUID []byte
				List []stockSlot
			}
		}
	}
	if err := json.Unmarshal(data, &stock); err != nil {
		return nil, err
	}

	slots := make(map[string]slotProfile)
	var emptyID [12]byte
	for _, box := range stock.Material.Info {
		if len(box.UUID) != len(emptyID) || bytes.Equal(box.UUID, emptyID[:]) {
			continue
		}
		uid := hex.EncodeToString(box.UUID)
		for _, slot := range box.List {
			if len(slot.ID) != 1 || slot.ID[0] < 'A' || slot.ID[0] > 'D' {
				continue
			}
			profile := slotProfile{
				Material: strings.ToUpper(strings.TrimSpace(slot.Material)),
				Color:    cfsColor(slot.Color),
				Brand:    strings.TrimSpace(slot.Brand),
				Name:     strings.TrimSpace(slot.Name),
			}
			if profile != (slotProfile{}) {
				slots[fmt.Sprintf("%s:%d", uid, slot.ID[0]-'A')] = profile
			}
		}
	}
	return slots, nil
}

func cfsColor(value string) string {
	value = strings.TrimSpace(value)
	if strings.HasPrefix(value, "#") {
		value = value[1:]
	} else if len(value) == 7 && value[0] == '0' {
		value = value[1:]
	}
	if len(value) == 6 {
		if _, err := hex.DecodeString(value); err == nil {
			return "#" + strings.ToUpper(value)
		}
	}
	return ""
}

func stockCFSProfiles(storage *os.Root) (map[string]slotProfile, error) {
	stock, err := bootfile.OpenDir(storage, crealityBoxDir)
	if err != nil {
		return nil, err
	}
	defer stock.Close()
	data, err := readRegular(stock, "material_box_info.json", maxDefault)
	if err != nil {
		return nil, err
	}
	return convertCFSProfiles(data)
}

func importCFSState(storage *os.Root) error {
	state, err := bootfile.OpenDir(storage, klipperStateDir)
	if errors.Is(err, fs.ErrNotExist) {
		// Base Platform layouts have no Klipper runtime state directory.
		return nil
	}
	if err != nil {
		return fmt.Errorf("open Klipper state directory: %w", err)
	}
	defer state.Close()
	if info, err := state.Lstat(boxStateFile); err == nil {
		if !info.Mode().IsRegular() {
			return fmt.Errorf("%s is not a regular file", boxStateFile)
		}
		return nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}

	slots, err := stockCFSProfiles(storage)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		log.Printf("Skipping Creality CFS import: %v", err)
	}
	if len(slots) == 0 {
		return nil
	}
	content, err := json.Marshal(struct {
		Slots map[string]slotProfile `json:"slots"`
	}{Slots: slots})
	if err != nil {
		return err
	}
	info, err := state.Stat(".")
	if err != nil {
		return err
	}
	owner := info.Sys().(*syscall.Stat_t)
	return install(state, boxStateFile, append(content, '\n'), owner)
}
