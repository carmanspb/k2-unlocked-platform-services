package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

func TestPrintWatchMethodsRelayAgentResults(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Agent     string         `json:"agent"`
			Method    string         `json:"method"`
			Arguments map[string]any `json:"arguments"`
		}
		if r.URL.Path != "/server/extensions/request" || r.Method != http.MethodPost {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("decode request: %v", err)
		}
		if request.Agent != "k2-print-watch" || request.Arguments["feature"] != "failed_print" {
			t.Errorf("changed agent request: %+v", request)
		}
		if request.Method == "print_watch_set_enabled" && request.Arguments["enabled"] != true {
			t.Errorf("changed set arguments: %+v", request.Arguments)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"result": map[string]any{
			"feature": "failed_print", "available": false, "enabled": false,
		}})
	}))
	defer server.Close()
	p := platform{moonraker: server.URL, printWatchAgent: "k2-print-watch",
		printWatchFeatureMethod: "print_watch_feature_get", printWatchEnabledMethod: "print_watch_set_enabled"}
	for _, call := range []struct {
		method func(context.Context, map[string]any) (any, error)
		args   map[string]any
	}{
		{p.printWatchGet, map[string]any{"feature": "failed_print"}},
		{p.printWatchSet, map[string]any{"feature": "failed_print", "enabled": true}},
	} {
		got, err := call.method(context.Background(), call.args)
		if err != nil {
			t.Fatal(err)
		}
		var result map[string]any
		if err := json.Unmarshal(got.(json.RawMessage), &result); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(result, map[string]any{"feature": "failed_print", "available": false, "enabled": false}) {
			t.Fatalf("agent response changed: %+v", result)
		}
	}
}
