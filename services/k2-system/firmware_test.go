package main

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFirmwareDecision(t *testing.T) {
	for _, tc := range []struct {
		version, platform, kernel string
		want, bad                 bool
	}{
		{"0.3.0-beta.10", "1.0.0", "6.18-k2", true, false},
		{"0.3.0-beta.10", "1.0.1", "6.18-k2", true, false},
		{"0.3.0-beta.10", "1.0.0", "6.18-k2-new", true, false},
		{"0.3.0-beta.10", "2.0.0", "6.18-k2", true, false},
		{"0.3.0-beta.9", "1.0.1", "6.18-k2-new", false, false},
		{"0.3.0-beta.2", "1.0.1", "6.18-k2-new", false, false},
		{"0.3.0", "1.0.1", "6.18-k2-new", true, false},
		{"../evil", "1.0.1", "6.18-k2-new", false, true},
	} {
		r := firmwareRelease{Version: tc.version, Platform: tc.platform, Kernel: tc.kernel, Firmware: strings.Repeat("a", 64), Installer: strings.Repeat("b", 64)}
		offer, err := r.offer("beta", "v0.3.0-beta.9", "1.0.0", "6.18-k2", "")
		if (offer != nil) != tc.want || (err != nil) != tc.bad {
			t.Fatalf("%+v: %v %v", tc, offer, err)
		}
	}
}

func TestFirmwareBaseChanges(t *testing.T) {
	for _, tc := range []struct {
		platform, kernel, alpine string
		want, bad                bool
	}{
		{"2.0.1", "6.18-k2", "3.25.1", false, false},
		{"2.0.2", "6.18-k2", "3.25.1", true, false},
		{"2.1.0-beta.1", "6.18-k2", "3.25.1", false, true},
		{"3.0.0", "6.18-k2", "3.25.1", true, false},
		{"2.0.1", "6.18-k2-new", "3.25.1", true, false},
		{"2.0.1", "6.18-k2", "3.25.2", true, false},
		{"2.0.1", "6.18-k2", "3.25", false, true},
		{"2.0.1", "6.18-k2", "", false, true},
		{"2.0.1", "6.18-k2", "3.25.1-beta", false, true},
	} {
		r := firmwareRelease{Version: "5.3.1", Platform: tc.platform, Kernel: tc.kernel, Alpine: &tc.alpine, Firmware: strings.Repeat("a", 64), Installer: strings.Repeat("b", 64)}
		offer, err := r.offer("stable", "5.3.0", "2.0.1", "6.18-k2", "3.25.1")
		if (offer != nil) != tc.want || (err != nil) != tc.bad {
			t.Fatalf("%+v: %v %v", tc, offer, err)
		}
	}
}

var localPrinterTransport = &http.Transport{}

type firmwareFiles map[string]string

func (f firmwareFiles) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Hostname() == "127.0.0.1" {
		return localPrinterTransport.RoundTrip(req)
	}
	body, ok := f[req.URL.String()]
	status := http.StatusOK
	if !ok {
		status = http.StatusNotFound
	}
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}, nil
}

func TestSignedFirmwareStage(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	public, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	base := t.TempDir()
	write := func(path, data string) {
		name := filepath.Join(base, path)
		if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("etc/apk/keys/k2-unlocked.rsa.pub", string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: public})))
	write("etc/apk/k2-unlocked.repositories", "https://dev.k2unlocked.org/beta/v1/armv7/Packages.adb\n")
	write("usr/lib/os-release", "K2_PLATFORM_VERSION=\"1.0.0\"\n")
	assembly := strings.Repeat("a", 64)
	write("etc/k2-unlocked/assembly-inputs.sha256", assembly+"\n")
	hash := func(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }
	kernel, err := os.ReadFile("/proc/sys/kernel/osrelease")
	if err != nil {
		t.Fatal(err)
	}
	alpine := "3.25.2"
	release := firmwareRelease{Version: "0.4.0-beta.1", Platform: "1.1.0", Kernel: strings.TrimSpace(string(kernel)), Alpine: &alpine, Firmware: hash("zip"), Installer: hash("ram"), Assemblies: map[string]string{assembly: "0.3.0-beta.9"}}
	raw, err := json.Marshal(release)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(raw)
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	const meta = "https://dev.k2unlocked.org/firmware/beta/latest.json"
	const assets = "https://github.com/carmanspb/k2-unlocked/releases/download/v0.4.0-beta.1/"
	files := firmwareFiles{meta: string(raw), meta + ".sig": string(sig), assets + "k2-unlocked-v0.4.0-beta.1.zip": "zip", assets + "updater.cpio.gz": "bad"}
	old := http.DefaultTransport
	http.DefaultTransport = files
	t.Cleanup(func() { http.DefaultTransport = old })
	p := platform{etc: filepath.Join(base, "etc"), runtime: t.TempDir(), firmwarePreferenceRoot: fixtureFirmwarePreference(t)}
	methods := map[string]method{}
	p.register(methods)
	ctx := t.Context()
	if _, err := p.firmwareCandidate(ctx); !os.IsNotExist(err) {
		t.Fatal("missing Alpine release", err)
	}
	write("etc/alpine-release", "invalid\n")
	if _, err := p.firmwareCandidate(ctx); err != invalidFirmware {
		t.Fatal("malformed Alpine release", err)
	}
	write("etc/alpine-release", alpine+"\n")
	if candidate, err := p.firmwareCandidate(ctx); err != nil || candidate.offer == nil {
		t.Fatal("new testing firmware should be offered with same Alpine and kernel", candidate.offer, err)
	}
	write("etc/alpine-release", "3.25.1\n")
	if _, apiErr := methods["firmware.check"](ctx, nil); apiErr != nil {
		t.Fatal(apiErr)
	}
	if _, apiErr := methods["firmware.stage"](ctx, json.RawMessage(`{"release_id":"bad","url":"other"}`)); apiErr == nil {
		t.Fatal("caller selected source")
	}
	candidate, err := p.firmwareCandidate(ctx)
	if err != nil || candidate.offer == nil || candidate.offer.ID != hash(string(raw)) {
		t.Fatal(candidate.offer, err)
	}
	request, _ := json.Marshal(firmwareRequest{ID: candidate.offer.ID})
	lock, e := p.packageLock()
	if e != nil {
		t.Fatal(e)
	}
	if _, failure := methods["firmware.stage"](ctx, request); failure == nil || failure.Code != "busy" {
		t.Fatal("APK transaction did not block firmware staging", failure)
	}
	lock.Close()
	for _, tc := range []struct{ state, id, code string }{
		{"printing", candidate.offer.ID, "printer_busy"},
		{"standby", hash("old"), "stale"},
		{"standby", candidate.offer.ID, "storage"},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, `{"result":{"status":{"motor_control":{"motor_ready":true},"webhooks":{"state":"ready"},"print_stats":{"state":"%s"},"idle_timeout":{"state":"Ready"}}}}`, tc.state)
		}))
		p.moonraker = srv.URL
		request, _ = json.Marshal(firmwareRequest{ID: tc.id})
		_, failure := methods["firmware.stage"](ctx, request)
		srv.Close()
		if failure == nil || failure.Code != tc.code {
			t.Fatal(tc.code, failure)
		}
	}
	destination := t.TempDir()
	root, err := os.OpenRoot(destination)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err = candidate.stage(ctx, root); err == nil {
		t.Fatal("accepted corrupt updater")
	}
	if entries, e := os.ReadDir(destination); e != nil || len(entries) != 0 {
		t.Fatal("partial download", entries, e)
	}
	files[assets+"updater.cpio.gz"] = "ram"
	if err = candidate.stage(ctx, root); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"firmware.zip": "zip", "installer.cpio.gz": "ram", "latest.json": string(raw), "latest.json.sig": string(sig)} {
		data, e := root.ReadFile(firmwareFolder + "/" + name)
		if e != nil || string(data) != want {
			t.Fatal(name, e)
		}
	}
	restored, e := p.stagedFirmware(root)
	if e != nil || restored.Stage != "staged" || restored.ID != candidate.offer.ID {
		t.Fatal(restored, e)
	}
	write("etc/k2-unlocked/firmware-version", release.Version)
	if v, e := p.firmwareCandidate(ctx); e != nil || v.offer != nil {
		t.Fatal("same version", e)
	}
	files[meta] += " "
	if _, e := p.firmwareCandidate(ctx); e == nil {
		t.Fatal("accepted modified metadata")
	}
}

func TestFirmwareStatus(t *testing.T) {
	p := platform{device: filepath.Join(t.TempDir(), "missing")}
	methods := map[string]method{}
	p.register(methods)
	for _, stage := range []string{"", "downloading", "failed", "staged"} {
		var want firmwareProgress
		if stage != "" {
			want = p.firmware.set(strings.Repeat("a", 64), stage)
		}
		got, e := methods["firmware.status"](t.Context(), nil)
		if e != nil || got != want {
			t.Fatal(got, e)
		}
	}
}
