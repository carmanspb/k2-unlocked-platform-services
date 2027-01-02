package command

import (
	"context"
	"testing"
	"time"
)

func TestRunLimits(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	got, err := Run(ctx, 4, "printf", "test")
	if err != nil || string(got) != "test" {
		t.Fatalf("command result = %q, %v", got, err)
	}
	if _, err := Run(ctx, 3, "printf", "test"); err == nil {
		t.Fatal("accepted excess command output")
	}
	timed, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if _, err := Run(timed, 4, "sleep", "10"); err == nil {
		t.Fatal("command was allowed to finish after its deadline")
	}
}

func TestRunWithStderrTail(t *testing.T) {
	stdout, stderr, err := RunWithStderr(t.Context(), 4, nil, "sh", "-c", "printf test; head -c 10000 /dev/zero >&2; printf end >&2; exit 7")
	if err == nil || stdout != nil || len(stderr) != 4096 || string(stderr[len(stderr)-3:]) != "end" {
		t.Fatalf("failure or stderr tail lost: stdout=%q stderr=%d error=%v", stdout, len(stderr), err)
	}
	stdout, stderr, err = RunWithStderr(t.Context(), 4, nil, "sh", "-c", "printf test; head -c 10000 /dev/zero >&2")
	if err != nil || string(stdout) != "test" || len(stderr) != 4096 {
		t.Fatalf("stderr changed command result: %q %d %v", stdout, len(stderr), err)
	}
}
