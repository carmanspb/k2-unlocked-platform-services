package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func loadingPrintService(t *testing.T) *service {
	t.Helper()
	dir := t.TempDir()
	c := config{PrintEnabled: true, PrintModelPath: filepath.Join(dir, "model"), PrintResultURL: "http://synthetic/result", RunnerPath: filepath.Join(dir, "runner"), ModelLoadTimeoutMS: 2000, CaptureIntervalMS: 60000}
	for _, ext := range []string{".param", ".bin"} {
		if err := os.WriteFile(c.PrintModelPath+ext, []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	script := "#!/bin/sh\nexec 3<&0\ncat <&3 >/dev/null &\necho load >> \"$0.loads\"\nwhile [ ! -f \"$0.ready\" ]; do sleep 0.01; done\nprintf R\nexec sleep 30\n"
	if err := os.WriteFile(c.RunnerPath, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	s := newService(c)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = s.printEnd(ctx)
	})
	return s
}

func TestConcurrentPrintResumeLoadsOneRunner(t *testing.T) {
	s := loadingPrintService(t)
	s.printing = &printSession{events: make(chan layerEvent, 1)}
	first := make(chan struct{})
	go func() { defer close(first); s.resumePrint() }()
	waitForPrintState(t, func() bool { _, err := os.Stat(s.config.RunnerPath + ".loads"); return err == nil })
	second := make(chan struct{})
	go func() { defer close(second); s.resumePrint() }()
	// Releasing startup lets both calls finish even on the buggy implementation.
	time.Sleep(40 * time.Millisecond)
	if err := os.WriteFile(s.config.RunnerPath+".ready", nil, 0600); err != nil {
		t.Fatal(err)
	}
	<-first
	<-second
	data, err := os.ReadFile(s.config.RunnerPath + ".loads")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(data), "load"); got != 1 {
		t.Fatalf("loaded %d runners for one print", got)
	}
}

func TestPrintEndCancelsModelLoading(t *testing.T) {
	s := loadingPrintService(t)
	started := make(chan struct{})
	go func() { defer close(started); _, _ = s.printStart() }()
	waitForPrintState(t, func() bool { _, err := os.Stat(s.config.RunnerPath + ".loads"); return err == nil })
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := s.printEnd(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(200 * time.Millisecond):
		t.Fatal("print end left model startup running")
	}
	if got := s.status().FailedPrint; got.Active || got.Monitoring {
		t.Fatalf("print end left session active: %+v", got)
	}
}
