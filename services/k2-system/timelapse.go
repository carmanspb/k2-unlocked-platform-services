package main

import (
	"context"
	"errors"
	"github.com/carmanspb/k2-unlocked-platform-services/internal/udisk"
	"os"
)

func (p *platform) timelapseGet(context.Context) (any, error) {
	root, err := udisk.Open(p.mount, p.device)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return timelapseSetting(root, nil)
}
func (p *platform) timelapseSet(_ context.Context, args map[string]any) (any, error) {
	enabled, ok := args["enabled"].(bool)
	if !ok || len(args) != 1 {
		return nil, operationError{"invalid_params", "Expected enabled boolean."}
	}
	root, err := udisk.Open(p.mount, p.device)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return timelapseSetting(root, &enabled)
}

func timelapseSetting(root *os.Root, enabled *bool) (any, error) {
	const marker = ".k2-unlocked/timelapse.enabled"
	if enabled != nil {
		if *enabled {
			f, err := root.OpenFile(marker, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
			if err == nil {
				err = f.Close()
			}
			if err != nil && !errors.Is(err, os.ErrExist) {
				return nil, err
			}
		} else if err := root.Remove(marker); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	info, err := root.Lstat(marker)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return map[string]bool{"enabled": err == nil && info.Mode().IsRegular()}, nil
}
