package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestBootMethods(t *testing.T) {
	p := &platform{}
	methods := map[string]method{}
	p.register(methods)
	for _, test := range []struct{ method, body string }{
		{"boot.set", `{"id":"A"}`}, {"boot.set", `{"id":"get"}`}, {"boot.set", `{"id":"creality","reboot":true}`}, {"boot.get", `{"id":"unlocked"}`},
	} {
		_, err := methods[test.method](context.Background(), json.RawMessage(test.body))
		if err == nil || err.Code != "invalid_params" {
			t.Fatalf("accepted %s: %v", test.body, err)
		}
	}
	p.change.Lock()
	defer p.change.Unlock()
	if _, err := methods["boot.set"](context.Background(), json.RawMessage(`{"id":"creality"}`)); err == nil || err.Code != "busy" {
		t.Fatalf("concurrent change: %v", err)
	}
}
func TestBootReadback(t *testing.T) {
	data := []byte(`{"id":"creality","running":"unlocked"}`)
	for _, selection := range []string{"get", "creality"} {
		result, err := readBootResult(data, selection)
		if err != nil || result.ID != "creality" || result.Running != "unlocked" {
			t.Fatal(result, err)
		}
	}
	for _, bad := range []string{string(data), `{"id":"unlocked"}`, `{"id":"A","running":"B"}`, "invalid"} {
		if _, err := readBootResult([]byte(bad), "unlocked"); err == nil {
			t.Fatal(bad)
		}
	}
}

func TestBootSetDoesNotQueryPrinterOrApplyHardwareDraft(t *testing.T) {
	queries := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		queries++
		http.Error(w, "Klipper unavailable", http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	p := platform{runtime: t.TempDir(), moonraker: srv.URL, hardwareDraft: &hardwareDraft{token: "unapplied", expires: time.Now().Add(time.Minute)}}
	calls := 0
	set := p.changeMethod(p.outsidePackageUpdate(bootSetMethod(func(ctx context.Context, id string) (any, error) {
		calls++
		if id != "creality" {
			t.Errorf("selection=%s", id)
		}
		return bootSelection{ID: id, Running: "unlocked"}, nil
	})))
	result, err := set(t.Context(), json.RawMessage(`{"id":"creality"}`))
	if err != nil || result.(bootSelection).ID != "creality" || calls != 1 || queries != 0 || p.hardwareDraft.token != "unapplied" {
		t.Fatalf("result=%v calls=%d queries=%d err=%v", result, calls, queries, err)
	}
}
