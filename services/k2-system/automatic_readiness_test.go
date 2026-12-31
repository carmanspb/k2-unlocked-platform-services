package main

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Stable 5.6.0 exposes these core ownership fields, but not filament_prompt.
// Newer releases additionally expose the startup-attendance prompt.
const automaticIdleLegacyStatus = `{"status":{"webhooks":{"state":"ready"},"print_stats":{"state":"standby"},"idle_timeout":{"state":"Ready"},"motor_control":{"motor_ready":true,"is_homing":false},"configfile":{"save_config_pending":false},"virtual_sdcard":{"is_active":false},"pause_resume":{"is_paused":false},"box":{"data_ready":true,"operation":null},"box_api":{"backend_ready":true,"active_request_id":null},"print_watch":{"print_active":false,"startup_retry_pending":false,"pause_requested":false,"failed_prompt_active":false,"no_extrusion_prompt_active":false,"no_extrusion_parking":false}}}`

func automaticStatus(t *testing.T, edits func(map[string]any)) printerStatus {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal([]byte(automaticIdleLegacyStatus), &doc); err != nil {
		t.Fatal(err)
	}
	edits(doc["status"].(map[string]any))
	b, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	var s printerStatus
	if err = json.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestAutomaticPackageOwnership(t *testing.T) {
	cases := []struct {
		name          string
		object, field string
		value         any
		want          bool
	}{
		{name: "legacy_standby", want: true},
		{"current_standby", "box", "filament_prompt", map[string]any{}, true},
		{"completed", "print_stats", "state", "complete", true},
		{"cancelled", "print_stats", "state", "cancelled", true},
		// Actual Scribbler Plus and Pro external startup prompt: standby,
		// selected file but SD inactive; after movement finishes timeout Ready.
		{"external_startup", "box", "filament_prompt", map[string]any{"kind": "insert", "start": true, "ready": false}, false},
		{"external_manual_pull", "box", "filament_prompt", map[string]any{"kind": "pull", "start": false}, false},
		{"cfs_loading", "box", "operation", map[string]any{"state": "running"}, false},
		{"cfs_waiting", "box", "operation", map[string]any{"state": "waiting"}, false},
		{"cfs_request", "box_api", "active_request_id", "session:1", false},
		{"active_sd", "virtual_sdcard", "is_active", true, false},
		{"paused", "pause_resume", "is_paused", true, false},
		{"printing", "print_stats", "state", "printing", false},
		{"bed_retry", "print_watch", "startup_retry_pending", true, false},
		{"pause_requested", "print_watch", "pause_requested", true, false},
		{"printing_watch", "print_watch", "print_active", true, false},
		{"failed_prompt", "print_watch", "failed_prompt_active", true, false},
		{"no_extrusion_prompt", "print_watch", "no_extrusion_prompt_active", true, false},
		{"no_extrusion_parking", "print_watch", "no_extrusion_parking", true, false},
		{"missing_sd", "virtual_sdcard", "is_active", nil, false},
		{"missing_pause", "pause_resume", "is_paused", nil, false},
		{"missing_watch", "print_watch", "print_active", nil, false},
		{"stale_box", "box", "data_ready", false, false},
		{"unknown_box_api", "box_api", "backend_ready", nil, false},
		{"faulted", "webhooks", "state", "shutdown", false},
		{"homing", "motor_control", "is_homing", true, false},
		{"not_motor_ready", "motor_control", "motor_ready", false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := automaticStatus(t, func(doc map[string]any) {
				if tc.object != "" {
					doc[tc.object].(map[string]any)[tc.field] = tc.value
				}
			})
			if got := automaticPackageIdle(s); got != tc.want {
				t.Fatal(got)
			}
		})
	}
}

func TestAutomaticPackageDiscoveryDefersWhileBusyOrUncertain(t *testing.T) {
	var response = automaticIdleLegacyStatus
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if response != "" && (r.URL.Query().Get("box") != "operation,data_ready,filament_prompt" || r.URL.Query().Get("virtual_sdcard") != "is_active") {
			t.Error(r.URL)
		}
		if response == "" {
			http.Error(w, "unavailable", 503)
			return
		}
		w.Write([]byte(`{"result":` + response + `}`))
	}))
	defer server.Close()
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	p := platform{runtime: t.TempDir(), etc: t.TempDir(), moonraker: server.URL, firmwarePreferenceRoot: func() (*os.Root, error) { return root.OpenRoot(".") }}
	if err = os.MkdirAll(filepath.Dir(p.autoFile()), 0755); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(p.autoFile(), []byte("on\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if !p.automaticPackageReady(t.Context()) {
		t.Fatal("legacy idle not allowed")
	}
	if err = root.Mkdir(firmwareFolder, 0700); err != nil {
		t.Fatal(err)
	}
	if !p.automaticPackageReady(t.Context()) {
		t.Fatal("ordinary firmware download blocked automatic update")
	}
	if err = root.WriteFile(firmwareFolder+"/pending.json", []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if p.automaticPackageReady(t.Context()) {
		t.Fatal("pending full firmware allowed update")
	}
	if err = root.Remove(firmwareFolder + "/pending.json"); err != nil {
		t.Fatal(err)
	}
	response = strings.Replace(automaticIdleLegacyStatus, `"operation":null`, `"operation":null,"filament_prompt":{"kind":"insert","start":true,"ready":false}`, 1)
	if p.automaticPackageReady(t.Context()) {
		t.Fatal("external startup allowed")
	}
	lock, e := p.packageLock()
	if e != nil {
		t.Fatal(e)
	}
	lock.Close()
	checked := packageState{ID: "reviewed", Packages: []packageChange{{Name: "k2-system", Version: "2-r0"}}, Checked: time.Now().Unix()}
	if err = p.savePackages(checked); err != nil {
		t.Fatal(err)
	}
	p.packageTick(t.Context())
	got, err := p.readPackages()
	if err != nil || got.Updating || got.ID != checked.ID {
		t.Fatal(got, err)
	}
	response = ""
	if p.automaticPackageReady(t.Context()) {
		t.Fatal("unavailable telemetry allowed automatic update")
	}
	// Existing manually requested package repair still permits unavailable
	// Klipper; the new strict path is deliberately not used there.
	if _, err = p.prepareUpdate(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	if !p.klipperIdle() {
		t.Fatal("manual offline repair regressed")
	}
}

func TestAutomaticPackageDirectKlipperRechecksOwnership(t *testing.T) {
	p := platform{runtime: t.TempDir()}
	path := filepath.Join(p.runtime, "klipper")
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("unix", filepath.Join(path, "klippy.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	for _, busy := range []bool{false, true} {
		go func() {
			c, e := l.Accept()
			if e != nil {
				return
			}
			defer c.Close()
			c.SetDeadline(time.Now().Add(time.Second))
			b := make([]byte, 8192)
			n, _ := c.Read(b)
			if !strings.Contains(string(b[:n]), `"filament_prompt"`) || !strings.Contains(string(b[:n]), `"virtual_sdcard"`) {
				t.Error("missing direct ownership query")
			}
			raw := automaticIdleLegacyStatus
			if busy {
				raw = strings.Replace(raw, `"is_active":false`, `"is_active":true`, 1)
			}
			c.Write([]byte(`{"id":1,"result":` + raw + "}\x03"))
		}()
		s, e := p.klipperUpdateStatusWithOwnership(false, true)
		if e != nil || automaticPackageIdle(s) == busy {
			t.Fatal(s, e)
		}
	}
}

func TestAutomaticPackageWorkerDeferralRetainsReviewedPlan(t *testing.T) {
	original := packageState{ID: "reviewed", Packages: []packageChange{{Name: "k2-system", Installed: "1-r0", Version: "2-r0"}}, Releases: []packageRelease{{Repository: "carmanspb/k2-unlocked-platform-services"}}, Updating: true, AutomaticJob: true, Job: "worker", Checked: 123}
	got := finishPackageWork(original, packageUpdateBusy)
	if got.Updating || got.AutomaticJob || got.Job != "" || got.Result != "" || got.ID != original.ID || got.Checked != original.Checked || len(got.Packages) != 1 || len(got.Releases) != 1 {
		t.Fatal(got)
	}
	for _, tc := range []struct {
		auto   bool
		result string
	}{{false, packageUpdateBusy}, {true, "Package update failed."}, {true, "Packages updated."}} {
		state := original
		state.AutomaticJob = tc.auto
		terminal := finishPackageWork(state, tc.result)
		if terminal.Updating || terminal.AutomaticJob || terminal.Job != original.Job || terminal.Result != tc.result || terminal.ID != "" || len(terminal.Packages) != 0 || len(terminal.Releases) != 0 {
			t.Fatal(terminal)
		}
	}
}
