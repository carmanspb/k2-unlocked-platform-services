package main

import (
	"compress/gzip"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/bootfile"
	"github.com/carmanspb/k2-unlocked-platform-services/internal/command"
)

type installRequest struct {
	ID        string `json:"release_id"`
	Confirmed bool   `json:"confirmed"`
}

func (j *firmwareJob) active() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	switch j.progress.Stage {
	case "downloading", "preparing", "restarting", "confirming":
		return true
	}
	return false
}

// The printhead switch can clear before the CFS finishes retracting.
// External spools use the same switch and need no CFS connection.
func firmwareFilamentCheck(status printerStatus) error {
	s := status.Status
	if s.Box.Operation.State == "running" || s.BoxAPI.Active != "" {
		return operationError{"printer_busy", "Wait for the filament operation to finish."}
	}
	if s.Filament.Detected == nil {
		return operationError{"filament_unknown", "Wait for the filament sensor before upgrading the firmware."}
	}
	if *s.Filament.Detected {
		return operationError{"filament_loaded", "Unload the filament before upgrading the firmware."}
	}
	return nil
}

func (p *platform) installFirmware(ctx context.Context, r installRequest) (any, error) {
	if !r.Confirmed {
		return nil, operationError{"invalid_params", "Confirm the firmware upgrade on the printer."}
	}
	return p.beginFirmware(ctx, firmwareRequest{ID: r.ID}, true)
}

// Read exactly the first regular member. Never unpack arbitrary paths or
// run the copy on UDISK. The entire compressed file is hashed before parsing.
func handoffScript(input io.Reader) ([]byte, error) {
	stream, err := gzip.NewReader(input)
	if err != nil {
		return nil, err
	}
	defer stream.Close()
	var header [110]byte
	if _, err = io.ReadFull(stream, header[:]); err != nil {
		return nil, err
	}
	mode, e1 := strconv.ParseUint(string(header[14:22]), 16, 32)
	size, e2 := strconv.ParseUint(string(header[54:62]), 16, 32)
	length, e3 := strconv.ParseUint(string(header[94:102]), 16, 32)
	const name = "handoff.py\x00"
	if e1 != nil || e2 != nil || e3 != nil || string(header[:6]) != "070701" || mode != 0100600 || size == 0 || size > 65536 || length != uint64(len(name)) {
		return nil, invalidFirmware
	}
	path := make([]byte, len(name)+((4-(110+len(name))%4)%4))
	if _, err = io.ReadFull(stream, path); err != nil || string(path[:len(name)]) != name {
		return nil, invalidFirmware
	}
	script := make([]byte, size)
	_, err = io.ReadFull(stream, script)
	return script, err
}

func prepareInstaller(dir *os.Root, ram, digest string) error {
	const name = "installer.cpio.gz"
	source, err := dir.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer source.Close()
	info, err := source.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > 64<<20 {
		return invalidFirmware
	}
	file, err := os.OpenFile(filepath.Join(ram, name), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer file.Close()
	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(file, hash), io.LimitReader(source, 64<<20+1))
	if err != nil || n != info.Size() || fmt.Sprintf("%x", hash.Sum(nil)) != digest {
		return invalidFirmware
	}
	if _, err = file.Seek(0, 0); err != nil {
		return err
	}
	script, err := handoffScript(file)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(ram, "handoff.py"), script, 0600)
}

func (p *platform) handoff(ctx context.Context, root *os.Root, v verifiedFirmware, diag *firmwareDiagnostic) (failure error) {
	var stderr []byte
	defer func() {
		if failure != nil {
			diag.fail(failure, stderr)
		}
	}()
	diag.mark("open verified firmware stage")
	dir, err := bootfile.OpenDir(root, firmwareFolder)
	if err != nil {
		return err
	}
	defer dir.Close()
	diag.mark("check pending firmware trial")
	if _, err = dir.Lstat("pending.json"); !errors.Is(err, os.ErrNotExist) {
		return invalidFirmware
	}
	diag.mark("preserve automatic package preference")
	if p.automaticPackages() {
		if err = bootfile.Publish(dir, "automatic-packages", []byte("on\n"), 0600, true); err != nil {
			return err
		}
	} else if err = dir.Remove("automatic-packages"); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	diag.mark("create private RAM workspace")
	ram, err := os.MkdirTemp(p.runtime, "firmware-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(ram)
	diag.mark("verify and prepare signed RAM installer")
	if err = prepareInstaller(dir, ram, v.release.Installer); err != nil {
		return err
	}
	script := filepath.Join(ram, "handoff.py")
	archive := filepath.Join(p.mount, firmwareFolder, "firmware.zip")
	diag.mark("check kernel handoff prerequisites")
	if _, err = os.Stat("/sbin/fsfreeze"); err != nil {
		return err
	}
	if _, err = os.Stat("/sys/kernel/kexec_loaded"); err != nil {
		return err
	}
	diag.mark("verify printer readiness")
	if !p.klipperReadyForUpdate(true) {
		return invalidFirmware
	}
	diag.mark("load candidate kernel")
	if _, stderr, err = command.RunWithStderr(ctx, 16384, diag.launcherEnv(), "/usr/bin/python3", "-IB", script, archive, v.release.Firmware); err != nil {
		return err
	}
	stderr = nil
	defer command.Run(context.Background(), 16384, "kexec", "--unload")
	diag.mark("verify candidate kernel loaded")
	loaded, e := os.ReadFile("/sys/kernel/kexec_loaded")
	if e != nil || string(loaded) != "1\n" {
		return invalidFirmware
	}
	p.firmware.mu.Lock()
	p.firmware.progress.Stage = "restarting"
	p.firmware.mu.Unlock()
	return p.stopForFirmware(script, diag, &stderr)
}

func (p *platform) stopForFirmware(script string, diag *firmwareDiagnostic, stderr *[]byte) error {
	stopped := []string{}
	defer func() {
		for i := len(stopped) - 1; i >= 0; i-- {
			rc(stopped[i], "start")
		}
	}()
	for _, name := range []string{"k2-moonraker", "k2-timelapse", "k2-print-watch", "k2-camera", "k2-creality-bridge", "nginx", "k2-klipper", hardwareBusService, "k2-touchscreen", "k2-touchscreen-backend"} {
		if _, err := os.Stat("/run/openrc/started/" + name); errors.Is(err, os.ErrNotExist) && name != "k2-moonraker" && name != "k2-klipper" {
			continue
		}
		if name == "k2-klipper" {
			diag.mark("recheck printer readiness before stopping Klipper")
		}
		if name == "k2-klipper" && !p.klipperReadyForUpdate(true) {
			return invalidFirmware
		}
		diag.mark("stop service " + name)
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 45*time.Second)
		_, output, stopErr := command.RunWithStderr(stopCtx, 16384, nil, "rc-service", name, "stop")
		stopCancel()
		if stopErr != nil {
			*stderr = output
			return stopErr
		}
		stopped = append(stopped, name)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	var err error
	defer cancel()
	diag.mark("execute candidate kernel handoff")
	_, *stderr, err = command.RunWithStderr(ctx, 16384, diag.launcherEnv(), "/usr/bin/python3", "-IB", script, "execute")
	if err != nil {
		return err
	}
	return errors.New("unexpected return from kexec")
}
