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
