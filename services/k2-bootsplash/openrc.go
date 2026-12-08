package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const splashService = "k2-bootsplash"

// Wait for OpenRC to finish its background start before marking a normal
// completion. A manual invocation does not set the completion flag.
func completeOpenRC() error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return markCompleted(ctx, "/run/openrc", "/run/k2-bootsplash.pid", os.Getpid(), func(ctx context.Context) error {
		cmd := exec.CommandContext(ctx, "/usr/libexec/rc/sbin/mark_service_stopped", splashService)
		// Do not pass the service script's RC_OPENRC_PID: it belongs to a
		// completed OpenRC start, not this process.
		cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}
		return cmd.Run()
	})
}

func markCompleted(ctx context.Context, state, pidfile string, pid int, mark func(context.Context) error) error {
	started := filepath.Join(state, "started", splashService)
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		_, err := os.Lstat(started)
		if err == nil {
			raw, err := os.ReadFile(pidfile)
			if err != nil {
				return err
			}
			if strings.TrimSpace(string(raw)) != strconv.Itoa(pid) {
				return errors.New("OpenRC splash PID does not match the completing process")
			}
			return mark(ctx)
		}
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		select {
		case <-ctx.Done():
			return errors.New("OpenRC splash start did not complete")
		case <-ticker.C:
		}
	}
}
