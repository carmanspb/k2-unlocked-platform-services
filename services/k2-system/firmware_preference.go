package main

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/bootfile"
	"github.com/carmanspb/k2-unlocked-platform-services/internal/udisk"
)

const firmwareChannelDir = ".k2-unlocked/system/platform"
const firmwareChannelFile = "firmware-channel"

type firmwareChannels struct {
	Installed string `json:"installed_channel"`
	Preferred string `json:"preferred_channel"`
}

func validFirmwareChannel(channel string) bool {
	return channel == "stable" || channel == "beta" || channel == "alpha"
}

func eligibleFirmwareChannel(preferred, target string) bool {
	return validFirmwareChannel(preferred) && validFirmwareChannel(target) &&
		(target == "stable" || target == preferred || (preferred == "alpha" && target == "beta"))
}

// Keep the preference on the existing verified UDISK platform-state path.
// The RAM updater replaces the writable slot and archived printer config,
// not this platform state; the installed APK feed remains image-owned.
func (p *platform) openFirmwarePreference() (*os.Root, error) {
	if p.firmwarePreferenceRoot != nil {
		return p.firmwarePreferenceRoot()
	}
	return udisk.Open(p.mount, p.device)
}

func readFirmwarePreference(root *os.Root, installed string) (firmwareChannels, error) {
	state := firmwareChannels{Installed: installed, Preferred: installed}
	dir, err := bootfile.OpenDir(root, firmwareChannelDir)
	if err != nil {
		return state, err
	}
	defer dir.Close()
	data, err := bootfile.Read(dir, firmwareChannelFile, 8, false)
	if errors.Is(err, os.ErrNotExist) {
		return state, nil
	}
	if err != nil {
		return state, err
	}
	channel := strings.TrimSuffix(string(data), "\n")
	if !validFirmwareChannel(channel) || string(data) != channel+"\n" {
		return state, invalidFirmware
	}
	state.Preferred = channel
	return state, nil
}

func (p *platform) firmwareChannelState() (firmwareChannels, error) {
	feed, err := p.feed()
	if err != nil {
		return firmwareChannels{}, err
	}
	installed, _ := p.updateSettings().installedFeed(feed)
	root, err := p.openFirmwarePreference()
	if err != nil {
		return firmwareChannels{}, err
	}
	defer root.Close()
	return readFirmwarePreference(root, installed)
}

func (p *platform) firmwareChannelGet(context.Context) (any, error) {
	return p.firmwareChannelState()
}

func (p *platform) firmwareChannelSet(_ context.Context, input struct {
	Channel string `json:"channel"`
}) (any, error) {
	if !validFirmwareChannel(input.Channel) {
		return nil, operationError{"invalid_params", "Choose Stable, Beta or Alpha."}
	}
	lock, err := p.packageLock()
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	if p.firmware.active() {
		return nil, packageBusy
	}
	feed, err := p.feed()
	if err != nil {
		return nil, err
	}
	installed, _ := p.updateSettings().installedFeed(feed)
	root, err := p.openFirmwarePreference()
	if err != nil {
		return nil, err
	}
	defer root.Close()
	state, err := readFirmwarePreference(root, installed)
	if err != nil {
		return nil, err
	}
	// Do not touch a pending/trial upgrade even if its original worker
	// disappeared. A preference change is never a firmware recovery action.
	if err = p.checkOrdinaryFirmwareStage(root); err != nil {
		return nil, err
	}

	changed := input.Channel != state.Preferred
	var retired bool
	if changed {
		if err = p.clearFirmwareAttempt(root); err != nil {
			return nil, operationError{"storage", "Could not clear the previous firmware upgrade status."}
		}
		retired, err = p.retireOrdinaryFirmwareStage(root)
		if err != nil {
			return nil, err
		}
	}
	if err = bootfile.Publish(root, firmwareChannelDir+"/"+firmwareChannelFile,
		[]byte(input.Channel+"\n"), 0600, true); err != nil {
		if retired {
			err = errors.Join(err, root.Rename(retiredFolder, firmwareFolder))
		}
		return nil, err
	}
	if changed {
		p.firmware.set("", "")
	}
	if retired {
		if err = cleanRetired(root); err != nil {
			return nil, err
		}
	}
	state.Preferred = input.Channel
	return state, nil
}

// Only an ordinary, signed download can be invalidated. Never remove a
// pending RAM handoff, trial receipt, backup or unexpected stage artifact.
func (p *platform) checkOrdinaryFirmwareStage(root *os.Root) error {
	dir, err := bootfile.OpenDir(root, firmwareFolder)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer dir.Close()
	handle, err := dir.Open(".")
	if err != nil {
		return err
	}
	defer handle.Close()
	files, err := handle.ReadDir(-1)
	if err != nil {
		return err
	}
	allowed := []string{"latest.json", "latest.json.sig", "firmware.zip", "installer.cpio.gz", "automatic-packages"}
	for _, file := range files {
		if !slices.Contains(allowed, file.Name()) || !file.Type().IsRegular() {
			return operationError{"busy", "Finish or recover the existing firmware upgrade first."}
		}
	}
	for _, name := range allowed[:4] {
		if !slices.ContainsFunc(files, func(file os.DirEntry) bool { return file.Name() == name }) {
			return operationError{"storage", "Firmware download storage is incomplete."}
		}
	}
	stage, err := p.stagedFirmware(root)
	if err != nil || stage.ID == "" {
		return operationError{"storage", "Could not verify the existing firmware download."}
	}
	return nil
}

func (p *platform) retireOrdinaryFirmwareStage(root *os.Root) (bool, error) {
	if err := p.checkOrdinaryFirmwareStage(root); err != nil {
		return false, err
	}
	if _, err := root.Lstat(firmwareFolder); errors.Is(err, os.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	if _, err := root.Lstat(retiredFolder); !errors.Is(err, os.ErrNotExist) {
		return false, operationError{"storage", "Previous firmware cleanup is incomplete."}
	}
	if err := root.Rename(firmwareFolder, retiredFolder); err != nil {
		return false, err
	}
	return true, nil
}
