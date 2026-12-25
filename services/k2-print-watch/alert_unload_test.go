package main

import (
	"encoding/json"
	"net/http"
	"os"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

func TestAcceptedAlertUnloadsAndResumeRearms(t *testing.T) {
	s, calls := alertPrintService(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`{"result":{"accepted":true}}`)) })
	script := "#!/bin/sh\nexec 3<&0\ncat <&3 >/dev/null &\necho $$ >> \"$0.pids\"\nprintf 'R\\000\\000\\000\\100\\000\\000\\000\\100'\nexec sleep 30\n"
	if err := os.WriteFile(s.config.RunnerPath, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	a := &agent{service: s}
	if err := a.updateSubscribedPrint(json.RawMessage(`{"print_watch":{"print_active":true},"print_stats":{"state":"printing"}}`), true); err != nil {
		t.Fatal(err)
	}
	waitForPrintState(t, func() bool { v := s.status().FailedPrint; return v.NotifyAccepted && !v.Monitoring })
	data, err := os.ReadFile(s.config.RunnerPath + ".pids")
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(pid, 0); err != syscall.ESRCH {
		t.Fatalf("accepted alert retained runner process: %v", err)
	}
	for _, raw := range []string{`{"print_stats":{"state":"paused"}}`, `{"print_stats":{"state":"printing"}}`} {
		if err := a.updateSubscribedPrint(json.RawMessage(raw), false); err != nil {
			t.Fatal(err)
		}
	}
	waitForPrintState(t, func() bool { return calls.Load() == 2 && !s.status().FailedPrint.Monitoring })
	if s.status().FailedPrint.Alerts != 2 {
		t.Fatal("resume did not rearm detection")
	}
}
