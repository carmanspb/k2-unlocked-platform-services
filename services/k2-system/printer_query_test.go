package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestReadinessQueriesAvoidFullSettings(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query().Get("configfile"); got != "save_config_pending" {
			t.Errorf("readiness requested configfile=%q", got)
		}
		fmt.Fprint(w, `{"result":{"status":{"configfile":{"save_config_pending":true}}}}`)
	}))
	defer server.Close()
	p := platform{moonraker: server.URL}
	for _, firmware := range []bool{false, true} {
		status, err := p.queryPrinter(context.Background(), firmware)
		if err != nil || !status.Status.Config.Pending {
			t.Fatalf("pending-save status lost: %+v %v", status, err)
		}
	}
}

func TestHardwareVerificationStillQueriesSettings(t *testing.T) {
	queries := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/printer/firmware_restart" {
			fmt.Fprint(w, `{"result":"ok"}`)
			return
		}
		queries++
		if !strings.Contains(r.URL.Query().Get("configfile"), "settings") {
			t.Error("hardware verification omitted settings")
		}
		fmt.Fprint(w, `{"result":{"status":{"webhooks":{"state":"ready"},"configfile":{"settings":{"box":{"retract_length":40}}}}}}`)
	}))
	defer server.Close()
	p := platform{moonraker: server.URL}
	if err := p.restartAndVerify(context.Background(), "dxc2", true); err != nil {
		t.Fatal(err)
	}
	if queries != 1 {
		t.Fatalf("hardware queries=%d", queries)
	}
}
