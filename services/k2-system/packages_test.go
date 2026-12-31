package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestAPKPlan(t *testing.T) {
	allowed := map[string]string{"k2-lib": "1-r0", "k2-system": "2-r0"}
	valid := "(1/2) Installing k2-lib (1-r0)\n(2/2) Upgrading k2-system (1-r0 -> 2-r0)\nOK: 5322 KiB in 18 packages\n"
	plan, err := parseChanges([]byte(valid), allowed)
	if err != nil || len(plan) != 2 || plan[0].Installed != "" || plan[1] != (packageChange{Name: "k2-system", Installed: "1-r0", Version: "2-r0"}) {
		t.Fatalf("%v %v", plan, err)
	}
	empty, err := parseChanges([]byte("OK: 5322 KiB in 18 packages\n"), allowed)
	if err != nil || len(empty) != 0 {
		t.Fatal(empty, err)
	}
	for _, bad := range []string{"", "OK", "(1/1) Purging k2-camera (1-r0)\nOK: done", strings.ReplaceAll(valid, "k2-system", "alpine-base"), strings.ReplaceAll(valid, "Upgrading", "Downgrading"), strings.ReplaceAll(valid, "2/2", "2/3"), strings.ReplaceAll(valid, "1/2", "2/2"), strings.ReplaceAll(valid, "k2-lib", "k2-../file")} {
		if _, err = parseChanges([]byte(bad), allowed); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}
func TestPackageAPIRejectsClientCommandsAndStalePlans(t *testing.T) {
	p := platform{runtime: t.TempDir(), etc: t.TempDir()}
	methods := map[string]method{}
	p.register(methods)
	for _, input := range []string{`{"package_id":"old"}`, `{"package_id":"x","args":["--allow-untrusted"]}`, `{}`} {
		if _, err := methods["packages.start"](t.Context(), json.RawMessage(input)); err == nil {
			t.Fatal(input)
		}
	}
	if _, err := methods["packages.automatic"](t.Context(), json.RawMessage(`{"enabled":true}`)); err != nil {
		t.Fatal(err)
	}
	other := platform{runtime: p.runtime, etc: p.etc}
	if !other.automaticPackages() {
		t.Fatal("lost preference")
	}
	if _, err := methods["packages.automatic"](t.Context(), json.RawMessage(`{"enabled":false}`)); err != nil || other.automaticPackages() {
		t.Fatal("automatic disable failed")
	}
}
func TestPackageLockAcrossDaemonRestart(t *testing.T) {
	p := platform{runtime: t.TempDir(), etc: t.TempDir()}
	lock, err := p.packageLock()
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	s := packageState{Updating: true, Job: "one", ID: "old"}
	if err = p.savePackages(s); err != nil {
		t.Fatal(err)
	}
	worker := exec.Command("sh", "-c", "read line")
	worker.ExtraFiles = []*os.File{lock}
	input, err := worker.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	if err = worker.Start(); err != nil {
		t.Fatal(err)
	}
	lock.Close()
	next := platform{runtime: p.runtime, etc: p.etc}
	status, err := next.packageStatus(t.Context())
	if err != nil || !status.(packageState).Updating {
		t.Fatal(status, err)
	}
	if _, err = next.startPackages(t.Context(), startPackages{ID: "old"}); !errors.Is(err, packageBusy) {
		t.Fatal(err)
	}
	methods := map[string]method{}
	next.register(methods)
	for _, name := range []string{"hardware.patch", "hardware.set", "service.set"} {
		if _, err := methods[name](t.Context(), json.RawMessage("{}")); err == nil || err.Code != "busy" {
			t.Fatalf("%s not blocked: %v", name, err)
		}
	}
	input.Close()
	_ = worker.Wait()
	status, err = next.packageStatus(t.Context())
	if err != nil || status.(packageState).Updating || status.(packageState).Result == "" || status.(packageState).ID != "" {
		t.Fatal(status, err)
	}
}
func TestPackagesRefuseBusyPrinter(t *testing.T) {
	for _, state := range []string{"printing", "paused", "error"} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte(`{"result":{"status":{"motor_control":{"motor_ready":true},"webhooks":{"state":"ready"},"print_stats":{"state":"` + state + `"},"idle_timeout":{"state":"Ready"}}}}`))
		}))
		defer srv.Close()
		p := platform{runtime: t.TempDir(), etc: t.TempDir(), moonraker: srv.URL}
		lock, err := p.packageLock()
		if err != nil {
			t.Fatal(err)
		}
		if err = p.savePackages(packageState{ID: "test", Packages: []packageChange{{Name: "k2-system"}}}); err != nil {
			t.Fatal(err)
		}
		lock.Close()
		_, err = p.startPackages(context.Background(), startPackages{ID: "test"})
		var oe operationError
		if !errors.As(err, &oe) || oe.code != "printer_busy" {
			t.Fatal(state, err)
		}
	}
}
func TestPackageKlipperInterlock(t *testing.T) {
	p := platform{runtime: t.TempDir()}
	path := filepath.Join(p.runtime, "klipper")
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if !p.klipperIdle() {
		t.Fatal("unavailable Klipper blocked package update")
	}
	l, err := net.Listen("unix", filepath.Join(path, "klippy.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	for _, state := range []string{"standby", "printing", "paused", "error"} {
		go func() {
			c, err := l.Accept()
			if err != nil {
				return
			}
			defer c.Close()
			c.SetDeadline(time.Now().Add(time.Second))
			b := make([]byte, 4096)
			n, _ := c.Read(b)
			if !strings.Contains(string(b[:n]), "objects/query") {
				return
			}
			c.Write([]byte(`{"id":1,"result":{"status":{"motor_control":{"motor_ready":false},"webhooks":{"state":"ready"},"print_stats":{"state":"` + state + `"},"idle_timeout":{"state":"Idle"}}}}` + "\x03"))
		}()
		if p.klipperIdle() != (state == "standby") {
			t.Fatal(state)
		}
	}
}

func TestSignedPackageSizes(t *testing.T) {
	plan := []packageChange{{Name: "k2-lib", Version: "2-r0"}}
	data := []byte(`[{"name":"k2-lib","version":"2-r0","installed-size":1000}]`)
	if !fitsPackages(data, plan, 32<<20) || fitsPackages(data, plan, 16<<20) || fitsPackages(nil, plan, 32<<20) {
		t.Fatal("bad space check")
	}
	plan[0].Version = "stale"
	if fitsPackages(data, plan, 32<<20) {
		t.Fatal("wrong version accepted")
	}
}

func TestK2UpgradeScope(t *testing.T) {
	index := []byte(`[
 {"name":"other","version":"9"},
 {"name":"k2-system","version":"2","depends":["libfoo>=1","!conflict"]},
 {"name":"k2-new","version":"1"},
 {"name":"libfoo","version":"2","depends":["libbar=1"]},
 {"name":"libbar","version":"1","depends":["libfoo"]},
 {"name":"conflict","version":"1"}
 ]`)
	targets, allowed, err := packageTargets(index)
	if err != nil || !slices.Equal(targets, []string{"k2-new", "k2-system"}) {
		t.Fatal(targets, err)
	}
	if len(allowed) != 4 || allowed["libfoo"] != "2" || allowed["libbar"] != "1" {
		t.Fatal(allowed)
	}
	output := "(1/3) Installing libfoo (2)\n(2/3) Installing k2-new (1)\n(3/3) Upgrading k2-system (1 -> 2)\nOK: done\n"
	if _, err = parseChanges([]byte(output), allowed); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"other (9)", "conflict (1)", "libfoo (3)", "apk-tools (2)"} {
		if _, err = parseChanges([]byte(strings.Replace(output, "libfoo (2)", name, 1)), allowed); err == nil {
			t.Fatal(name)
		}
	}
	targets, _, err = packageTargets([]byte(`[{"name":"other","version":"2"}]`))
	if err != nil || len(targets) != 0 {
		t.Fatal(targets, err)
	}
}

func TestMissingUpdateFiles(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	defer server.Close()
	for _, file := range []string{"Packages.adb", "latest.json", "latest.json.sig"} {
		address := server.URL + "/" + file
		kind := "Firmware"
		var err error
		if file == indexName {
			kind = "Package"
			err = download(t.Context(), address, filepath.Join(t.TempDir(), file), 1024)
		} else {
			_, err = fetchMetadata(t.Context(), address, 1024)
		}
		reported := updateCheckError(kind, err)
		if reported.code != "check_failed" || !strings.Contains(reported.message, file) || !strings.Contains(reported.message, "HTTP 404") || strings.Contains(reported.message, server.URL) {
			t.Fatal(reported)
		}
	}
	if strings.Contains(updateCheckError("Package", errors.New("bad signature")).message, "connection") {
		t.Fatal("verification error misreported as network outage")
	}
}

func TestPackageAndFirmwareReleaseTerminology(t *testing.T) {
	for _, tc := range []struct{ kind, operation string }{{"Package", "update"}, {"Firmware", "upgrade"}} {
		for _, issue := range []struct {
			err     error
			message string
		}{
			{errors.New("invalid signature"), "Could not verify the " + strings.ToLower(tc.kind) + " " + tc.operation + "."},
			{updateHTTPError{"latest.json", 404}, tc.kind + " " + tc.operation + "s unavailable (HTTP 404)\nlatest.json was not found"},
			{&url.Error{Op: "GET", URL: "https://private.example", Err: errors.New("timeout")}, "Could not reach the " + strings.ToLower(tc.kind) + " " + tc.operation + " server. Check your connection."},
		} {
			got := updateCheckError(tc.kind, issue.err)
			if got.code != "check_failed" || got.message != issue.message {
				t.Fatal(got)
			}
		}
	}
}
