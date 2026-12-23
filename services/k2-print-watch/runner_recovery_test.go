package main

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"testing"
)

func TestResumeRestartsExitedRunner(t *testing.T) {
	s, _ := alertPrintService(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`{"result":{"accepted":true}}`)) })
	if err := os.WriteFile(s.config.RunnerPath, []byte("#!/bin/sh\nexec 3<&0\ncat <&3 >/dev/null &\nprintf R\nexit 0\n"), 0755); err != nil {
		t.Fatal(err)
	}
	a := &agent{service: s}
	if err := a.updateSubscribedPrint(json.RawMessage(`{"print_watch":{"print_active":true},"print_stats":{"state":"printing"}}`), true); err != nil {
		t.Fatal(err)
	}
	waitForPrintState(t, func() bool { v := s.status().FailedPrint; return v.Active && !v.Monitoring && v.LastError != "" })
	if err := os.WriteFile(s.config.RunnerPath, []byte("#!/bin/sh\nexec 3<&0\ncat <&3 >/dev/null &\nprintf 'R\\000\\000\\000\\000'\nexec sleep 30\n"), 0755); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{`{"print_stats":{"state":"paused"}}`, `{"print_stats":{"state":"printing"}}`} {
		if err := a.updateSubscribedPrint(json.RawMessage(raw), false); err != nil {
			t.Fatal(err)
		}
	}
	if !s.status().FailedPrint.Monitoring {
		t.Fatal("resume did not restart the exited runner")
	}
	waitForPrintState(t, func() bool { v := s.status().FailedPrint; return v.Frames > 0 && v.LastError == "" })
	if err := s.printEnd(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s.status().FailedPrint.Monitoring {
		t.Fatal("print end left replacement runner active")
	}
}
