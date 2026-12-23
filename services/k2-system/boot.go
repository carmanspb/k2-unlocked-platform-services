package main

import (
	"context"
	"encoding/json"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/command"
)

type bootSelection struct {
	ID      string `json:"id"`
	Running string `json:"running"`
}

func firmwareID(id string) bool { return id == "unlocked" || id == "creality" }

func readBootResult(data []byte, requested string) (bootSelection, error) {
	var result bootSelection
	if json.Unmarshal(data, &result) != nil || !firmwareID(result.ID) || !firmwareID(result.Running) || (requested != "get" && result.ID != requested) {
		return bootSelection{}, operationError{"operation_failed", "Could not verify the default firmware. Open System again to check."}
	}
	return result, nil
}

func bootFirmware(ctx context.Context, selection string) (any, error) {
	// The rootfs helper holds the same boot lock as the installer and checks the
	// slot identities again before writing. Never invoke the shared UDISK copy.
	data, err := command.Run(ctx, 1024, "/usr/bin/k2-switch", "--firmware", selection)
	if err != nil {
		return nil, operationError{"unavailable", "Boot firmware unavailable. Check both installations and the boot state."}
	}
	return readBootResult(data, selection)
}

func (p *platform) bootGet(ctx context.Context) (any, error) {
	return bootFirmware(ctx, "get")
}

func bootSetMethod(selectFirmware func(context.Context, string) (any, error)) method {
	return params(func(ctx context.Context, input struct{ ID string }) (any, error) {
		if !firmwareID(input.ID) {
			return nil, operationError{"invalid_params", "Choose K2 Unlocked or Creality."}
		}
		return selectFirmware(ctx, input.ID)
	})
}
