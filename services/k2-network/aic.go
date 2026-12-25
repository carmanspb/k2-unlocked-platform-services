package main

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/bootfile"
)

func stageAIC(installed *os.Root, temp, device string) error {
	chip := map[string]string{"C08D": "8800dc", "0082": "8800d80"}[device]
	if chip == "" {
		return errors.New("unsupported AIC device")
	}
	required := map[string]bool{"aic_userconfig_" + chip + ".txt": true, "fw_adid_" + chip + "_u02.bin": true,
		"fw_patch_" + chip + "_u02.bin": true, "fw_patch_table_" + chip + "_u02.bin": true}
	if device == "C08D" {
		for _, part := range []string{"patch", "patch_tbl", "calib"} {
			required["fmacfw_"+part+"_8800dc_u02.bin"] = true
		}
	} else {
		required["fmacfw_8800d80_u02.bin"] = true
	}
	allowed := regexp.MustCompile(`^(fw|fmacfw|lmacfw|aic)_[a-z0-9_]*` + chip + `[a-z0-9_]*\.(bin|txt)$`)
	dir, err := installed.Open(".")
	if err != nil {
		return err
	}
	defer dir.Close()
	names, err := dir.Readdirnames(-1)
	if err != nil {
		return err
	}
	total := 0
	for _, name := range names {
		if !allowed.MatchString(name) {
			continue
		}
		data, err := bootfile.Read(installed, name, 4<<20, true)
		if err != nil {
			return err
		}
		total += len(data)
		if len(data) == 0 || total > 16<<20 {
			return errors.New("invalid AIC firmware size")
		}
		if err = os.WriteFile(filepath.Join(temp, name), data, 0600); err != nil {
			return err
		}
		delete(required, name)
	}
	if len(required) != 0 {
		return errors.New("incomplete AIC firmware or calibration")
	}
	return nil
}

func aicDevice(installed *os.Root) (string, error) {
	data, err := bootfile.Read(installed, "aic-device", 8, true)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	device := strings.TrimSpace(string(data))
	if device != "0082" && device != "C08D" {
		return "", errors.New("unsupported radio bundle")
	}
	return device, nil
}
