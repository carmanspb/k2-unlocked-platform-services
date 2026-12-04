// Package command runs platform helpers with time and output limits.
package command

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"time"
)

type boundedOutput struct {
	data  bytes.Buffer
	limit int
}

func (out *boundedOutput) Write(data []byte) (int, error) {
	left := out.limit - out.data.Len()
	if len(data) > left {
		n, _ := out.data.Write(data[:left])
		return n, errors.New("helper output exceeded its size limit")
	}
	return out.data.Write(data)
}

func Run(ctx context.Context, limit int, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}
	cmd.WaitDelay = time.Second
	out := boundedOutput{limit: limit}
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("%s failed: %w", name, err)
	}
	return out.data.Bytes(), nil
}
