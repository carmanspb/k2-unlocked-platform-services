package main

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
)

func TestEnableReattachesCurrentPrint(t *testing.T) {
	s, _ := alertPrintService(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`{"result":{"accepted":true}}`)) })
	s.printEnabled = false
	a := &agent{service: s}
	if err := a.updateSubscribedPrint(json.RawMessage(`{"print_watch":{"print_active":true},"print_stats":{"state":"printing"}}`), true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.setFeature(context.Background(), "failed_print", true); err != nil {
		t.Fatal(err)
	}
	if got := s.status().FailedPrint; !got.Monitoring {
		t.Fatalf("enabled during active print without monitoring: %+v", got)
	}
	if _, err := s.setFeature(context.Background(), "failed_print", false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.setFeature(context.Background(), "failed_print", true); err != nil {
		t.Fatal(err)
	}
	if !s.status().FailedPrint.Monitoring {
		t.Fatal("off/on lost the current print")
	}
}

func TestEnableWaitsForPreparedPrintingState(t *testing.T) {
	for _, raw := range []string{
		`{"print_watch":{"print_active":false},"print_stats":{"state":"printing"}}`,
		`{"print_watch":{"print_active":true},"print_stats":{"state":"paused"}}`,
		`{"print_watch":{"print_active":false},"print_stats":{"state":"complete"}}`,
	} {
		t.Run(raw, func(t *testing.T) {
			s := loadingPrintService(t)
			s.printEnabled = false
			a := &agent{service: s}
			if err := a.updateSubscribedPrint(json.RawMessage(raw), true); err != nil {
				t.Fatal(err)
			}
			if _, err := s.setFeature(context.Background(), "failed_print", true); err != nil {
				t.Fatal(err)
			}
			if s.status().FailedPrint.Active {
				t.Fatal("monitoring started outside a prepared print")
			}
		})
	}
}

func TestLiveEnableAfterRemotePrintStart(t *testing.T) {
	s, _ := alertPrintService(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`{"result":{"accepted":true}}`)) })
	s.printEnabled = false
	a := &agent{service: s}
	c := s.config
	c.PrintStartMethod = "print_watch.print_start"
	if err := a.dispatch(c, rpcMessage{Method: c.PrintStartMethod}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.setFeature(context.Background(), "failed_print", true); err != nil {
		t.Fatal(err)
	}
	if !s.status().FailedPrint.Monitoring {
		t.Fatal("remote print-start eligibility was lost")
	}
}
