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

// stderrTail retains only the final bytes without failing or interrupting a helper.
// Callers must classify the private diagnostic output before logging it.
type stderrTail struct {
	data  []byte
	limit int
}

func (out *stderrTail) Write(data []byte) (int, error) {
	n := len(data)
	if n >= out.limit {
		out.data = append(out.data[:0], data[n-out.limit:]...)
	} else {
		if excess := len(out.data) + n - out.limit; excess > 0 {
			copy(out.data, out.data[excess:])
			out.data = out.data[:len(out.data)-excess]
		}
		out.data = append(out.data, data...)
	}
	return n, nil
}

func Run(ctx context.Context, limit int, name string, args ...string) ([]byte, error) {
	return run(ctx, limit, nil, nil, name, args...)
}

// RunWithStderr retains a bounded private diagnostic tail separately from stdout.
// The existing stdout limit and subprocess outcome remain unchanged.
func RunWithStderr(ctx context.Context, limit int, extraEnv []string, name string, args ...string) ([]byte, []byte, error) {
	tail := stderrTail{limit: 4096}
	stdout, err := run(ctx, limit, &tail, extraEnv, name, args...)
	if err != nil && ctx.Err() != nil {
		err = errors.Join(err, ctx.Err())
	}
	return stdout, tail.data, err
}

func run(ctx context.Context, limit int, stderr *stderrTail, extraEnv []string, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = append([]string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}, extraEnv...)
	cmd.WaitDelay = time.Second
	out := boundedOutput{limit: limit}
	cmd.Stdout = &out
	if stderr != nil {
		cmd.Stderr = stderr
	}
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("%s failed: %w", name, err)
	}
	return out.data.Bytes(), nil
}
