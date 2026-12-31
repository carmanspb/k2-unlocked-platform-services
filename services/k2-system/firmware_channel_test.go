package main

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFeedURLGeneratedShapes(t *testing.T) {
	p := platform{etc: t.TempDir()}
	if err := os.MkdirAll(filepath.Dir(p.repoFile()), 0700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		url string
		ok  bool
	}{
		{"https://k2unlocked.org/apk/v2/armv7/Packages.adb", true},
		{"https://dev.k2unlocked.org/alpha/v2/armv7/Packages.adb", true},
		{"https://dev.k2unlocked.org/beta/v2/armv7/Packages.adb", true},
		{"https://dev.k2unlocked.org/alpha/v2.0.4-alpha.1/armv7/Packages.adb", true},
		{"https://dev.k2unlocked.org/beta/v2.0.5-beta.1/armv7/Packages.adb", true},
		{"https://dev.k2unlocked.org/beta/v2.0.6/armv7/Packages.adb", true},
		{"https://dev.k2unlocked.org/alpha/v2.0.6/armv7/Packages.adb", true},
		{"https://dev.k2unlocked.org/alpha/v2.0.6-rc.1/armv7/Packages.adb", true},
		{"https://k2unlocked.org/apk/v2.0.6/armv7/Packages.adb", false},
		{"https://k2unlocked.org/apk/v2.0.4-alpha.1/armv7/Packages.adb", false},
		{"https://dev.k2unlocked.org/stable/v2.0.6/armv7/Packages.adb", false},
		{"https://dev.k2unlocked.org/alpha/v2.0/armv7/Packages.adb", false},
		{"https://dev.k2unlocked.org/alpha/v2.0.6-evil.1/armv7/Packages.adb", false},
		{"https://dev.k2unlocked.org/alpha/v2.0.6/../armv7/Packages.adb", false},
		{"https://dev.k2unlocked.org/alpha/v2.0.6/armv7/Packages.adb?x=1", false},
		{"https://dev.k2unlocked.org.evil/alpha/v2/armv7/Packages.adb", false},
		{"https://dev.k2unlocked.org@evil/alpha/v2/armv7/Packages.adb", false},
		{"http://dev.k2unlocked.org/alpha/v2/armv7/Packages.adb", false},
		{"https://dev.k2unlocked.org/beta/v2/arm64/Packages.adb", false},
	} {
		if err := os.WriteFile(p.repoFile(), []byte(tc.url+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		url, err := p.feed()
		if (err == nil) != tc.ok || (tc.ok && url != tc.url) {
			t.Fatalf("%s: %s %v", tc.url, url, err)
		}
	}
}

func TestFirmwareChannels(t *testing.T) {
	for _, tc := range []struct {
		source, installed, target string
		want, bad                 bool
	}{
		{"alpha", "5.7.0-alpha.1", "5.7.0-alpha.2", true, false},
		{"alpha", "5.7.0-alpha.99", "5.7.0-beta.1", true, false},
		{"alpha", "5.7.0-alpha.1", "5.8.0-beta.1", true, false},
		{"alpha", "5.8.0-alpha.1", "5.7.0-beta.5", false, false},
		{"alpha", "5.7.0-alpha.2", "5.7.0-alpha.2", false, false},
		{"alpha", "5.7.0-alpha.2", "5.7.0", true, false},
		{"beta", "5.7.0-beta.1", "5.8.0-alpha.5", false, true},
		{"beta", "5.7.0-beta.1", "5.7.0-beta.2", true, false},
		{"beta", "5.7.0-beta.2", "5.7.0-beta.1", false, false},
		{"stable", "5.6.0", "5.7.0-beta.1", false, true},
		{"stable", "5.6.0", "5.7.0", false, false},
		{"stable", "5.7.0-beta.1", "5.7.0", true, false},
		{"alpha", "5.6.0", "5.7.0-alpha.1", true, false},
		{"alpha", "5.6.0", "5.7.0-beta.1", true, false},
	} {
		r := firmwareRelease{Version: tc.target, Platform: "2.0.6", Kernel: "6.18-k2", Firmware: strings.Repeat("a", 64), Installer: strings.Repeat("b", 64)}
		offer, err := r.offer(tc.source, tc.installed, "2.0.6", "6.18-k2", "")
		if (offer != nil) != tc.want || (err != nil) != tc.bad {
			t.Fatalf("%+v: %v %v", tc, offer, err)
		}
	}
}

type firmwareTransport func(*http.Request) (*http.Response, error)

func (f firmwareTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

// Exercise signed alpha/beta selection, public API checks/admission,
// stage payload hash verification and the same selection recheck used before
// handoff. Temporary storage never mounts a device or invokes kexec.
func TestSignedFirmwareChannelSelection(t *testing.T) {
	t.Run("shipped", func(t *testing.T) {
		testSignedFirmwareChannelSelection(t, defaultUpdateEndpoints())
	})
	t.Run("configured", func(t *testing.T) {
		testSignedFirmwareChannelSelection(t, testUpdateEndpoints())
	})
}

func testSignedFirmwareChannelSelection(t *testing.T, endpoints updateEndpoints) {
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
		t.Helper()
		name := filepath.Join(base, path)
		if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	const alphaFeed = "https://dev.k2unlocked.org/alpha/v2.0.6/armv7/Packages.adb\n"
	write("etc/apk/keys/k2-unlocked.rsa.pub", string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: public})))
	write("etc/apk/k2-unlocked.repositories", alphaFeed)
	write("etc/k2-unlocked/firmware-version", "5.7.0-alpha.1\n")
	write("usr/lib/os-release", "K2_PLATFORM_VERSION=\"2.0.6\"\n")
	hash := func(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }
	kernel, err := os.ReadFile("/proc/sys/kernel/osrelease")
	if err != nil {
		t.Fatal(err)
	}
	alpine := "3.25.1"
	write("etc/alpine-release", alpine+"\n")
	metadata := firmwareRelease{Platform: "2.0.6", Kernel: strings.TrimSpace(string(kernel)), Alpine: &alpine, Firmware: hash("zip"), Installer: hash("ram")}
	files := firmwareFiles{}
	put := func(channel, version string) string {
		t.Helper()
		metadata.Version = version
		raw, err := json.Marshal(metadata)
		if err != nil {
			t.Fatal(err)
		}
		digest := sha256.Sum256(raw)
		sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
		if err != nil {
			t.Fatal(err)
		}
		url := endpoints.firmwareURL(channel)
		files[url], files[url+".sig"] = string(raw), string(sig)
		assets := "https://github.com/carmanspb/k2-unlocked/releases/download/v" + version + "/"
		files[assets+"k2-unlocked-v"+version+".zip"], files[assets+"updater.cpio.gz"] = "zip", "ram"
		id, err := firmwareOfferID(raw)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	alphaID := put("alpha", "5.7.0-alpha.2")
	betaID := put("beta", "5.7.0-beta.1")
	old := http.DefaultTransport
	http.DefaultTransport = files
	t.Cleanup(func() { http.DefaultTransport = old })
	p := platform{etc: filepath.Join(base, "etc"), runtime: t.TempDir(), firmwarePreferenceRoot: fixtureFirmwarePreference(t), endpoints: endpoints}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"result":{"status":{"motor_control":{"motor_ready":true},"webhooks":{"state":"ready"},"print_stats":{"state":"standby"},"idle_timeout":{"state":"Ready"},"filament_switch_sensor filament_sensor":{"filament_detected":false}}}}`)
	}))
	defer srv.Close()
	p.moonraker = srv.URL
	methods := map[string]method{}
	p.register(methods)
	ctx := t.Context()
	// Existing touchscreen clients request a single offer and submit only its
	// signed ID (plus confirmation for install). No promotion UI or flag.
	check := func(want string) {
		t.Helper()
		value, failure := methods["firmware.check"](ctx, nil)
		if failure != nil {
			t.Fatal(failure)
		}
		state := value.(map[string]any)
		offer := state["release"].(*firmwareOffer)
		if len(state) != 3 || (want == "" && offer != nil) ||
			(want != "" && (offer == nil || offer.ID != want)) {
			t.Fatalf("want %q: %v", want, state)
		}
	}
	checkFailed := func() {
		t.Helper()
		if _, failure := methods["firmware.check"](ctx, nil); failure == nil || failure.Code != "check_failed" {
			t.Fatal("invalid check accepted", failure)
		}
	}
	check(betaID) // Same numeric version: beta outranks even a higher alpha suffix.
	if _, exists := methods["firmware.check_beta"]; exists {
		t.Fatal("unneeded separate channel check")
	}
	for _, tc := range []struct{ id, code string }{
		{alphaID, "stale"},  // A newer eligible beta superseded this alpha.
		{betaID, "storage"}, // Admission passed; host test has no physical UDISK.
	} {
		for _, name := range []string{"firmware.stage", "firmware.install"} {
			// Exact public request shape used by the existing touchscreen.
			body := fmt.Sprintf(`{"release_id":%q}`, tc.id)
			if name == "firmware.install" {
				body = fmt.Sprintf(`{"release_id":%q,"confirmed":true}`, tc.id)
			}
			_, failure := methods[name](ctx, json.RawMessage(body))
			if failure == nil || failure.Code != tc.code {
				t.Fatalf("%s %+v: %v", name, tc, failure)
			}
		}
	}
	req := firmwareRequest{ID: betaID}
	chosen, err := p.selectedFirmware(ctx, req)
	if err != nil || chosen.offer == nil || chosen.channels.Installed != "alpha" ||
		chosen.release.Version != "5.7.0-beta.1" {
		t.Fatal(chosen.offer, err)
	}
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err = chosen.stage(ctx, root); err != nil {
		t.Fatal(err)
	}
	staged, err := p.stagedFirmware(root)
	if err != nil || staged.ID != betaID {
		t.Fatal(staged, err)
	}
	// The installed feed is never rewritten by check, stage or selection.
	if _, err = p.selectedFirmware(ctx, req); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(p.repoFile()); err != nil || string(data) != alphaFeed {
		t.Fatal("changed source feed", err)
	}
	betaNewID := put("beta", "5.7.0-beta.2")
	check(betaNewID)
	if _, err = p.selectedFirmware(ctx, req); err == nil {
		t.Fatal("accepted superseded beta")
	}
	alphaNewID := put("alpha", "5.8.0-alpha.1")
	check(alphaNewID) // Numeric version outranks a beta of a lower base.
	alphaReq := firmwareRequest{ID: alphaNewID}
	if chosen, err = p.selectedFirmware(ctx, alphaReq); err != nil ||
		chosen.channels.Installed != "alpha" || chosen.release.Version != "5.8.0-alpha.1" {
		t.Fatal("same-channel alpha selection", chosen, err)
	}
	alphaRoot, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer alphaRoot.Close()
	if err = chosen.stage(ctx, alphaRoot); err != nil {
		t.Fatal(err)
	}
	if staged, err := p.stagedFirmware(alphaRoot); err != nil || staged.ID != alphaNewID {
		t.Fatal(staged, err)
	}
	if _, err = p.selectedFirmware(ctx, firmwareRequest{ID: betaNewID}); err == nil {
		t.Fatal("accepted beta superseded by newer alpha")
	}
	betaNewID = put("beta", "5.8.0-beta.1")
	check(betaNewID)
	// The same post-download admission check must reject a staged alpha
	// when beta advances, rather than substitute a different signed image.
	if _, err = p.selectedFirmware(ctx, alphaReq); err == nil {
		t.Fatal("accepted staged alpha superseded by beta")
	}
	write("etc/k2-unlocked/firmware-version", "5.9.0-alpha.1\n")
	check("") // Neither signed target is newer.
	if _, err = p.selectedFirmware(ctx, firmwareRequest{ID: betaNewID}); err == nil {
		t.Fatal("accepted downgrade")
	}
	write("etc/k2-unlocked/firmware-version", "5.7.0-alpha.1\n")

	alphaURL := endpoints.firmwareURL("alpha")
	betaURL := endpoints.firmwareURL("beta")
	delete(files, betaURL)
	delete(files, betaURL+".sig")
	check(alphaNewID) // A not-yet-published beta is not an error for alpha.
	betaNewID = put("beta", "5.8.0-beta.1")
	delete(files, alphaURL)
	delete(files, alphaURL+".sig")
	check(betaNewID) // Explicit installed identity permits an alpha to follow beta.
	delete(files, betaURL)
	delete(files, betaURL+".sig")
	check("") // Neither channel is published.
	alphaNewID = put("alpha", "5.8.0-alpha.1")
	betaNewID = put("beta", "5.8.0-beta.1")
	files[betaURL+".sig"] = "bad signature"
	checkFailed()
	if _, err = p.selectedFirmware(ctx, firmwareRequest{ID: alphaNewID}); err == nil {
		t.Fatal("fell back to a lower release after invalid signature")
	}
	betaNewID = put("beta", "5.8.0-beta.1")
	delete(files, betaURL+".sig")
	checkFailed() // Missing signature is not an absent publication.
	betaNewID = put("beta", "5.8.0-beta.1")
	http.DefaultTransport = firmwareTransport(func(req *http.Request) (*http.Response, error) {
		if req.URL.String() == betaURL {
			return nil, errors.New("transport unavailable")
		}
		return files.RoundTrip(req)
	})
	checkFailed() // A failed request must not silently pick the lower alpha.
	http.DefaultTransport = files
	put("alpha", "5.8.0-beta.2")
	checkFailed() // Authenticated metadata must match its own endpoint.
	alphaNewID = put("alpha", "5.8.0-alpha.1")
	files[alphaURL] += " "
	checkFailed()
	alphaNewID = put("alpha", "5.8.0-alpha.1")

	// A legacy alpha build is resolved only by its own signed assembly map.
	assembly := strings.Repeat("c", 64)
	write("etc/k2-unlocked/assembly-inputs.sha256", assembly+"\n")
	if err := os.Remove(filepath.Join(base, "etc/k2-unlocked/firmware-version")); err != nil {
		t.Fatal(err)
	}
	metadata.Assemblies = map[string]string{assembly: "5.7.0-alpha.1"}
	betaNewID = put("beta", "5.8.0-beta.1")
	checkFailed() // Beta's signed map cannot establish installed alpha identity.
	put("alpha", "5.8.0-alpha.1")
	check(betaNewID)
	delete(files, alphaURL)
	delete(files, alphaURL+".sig")
	checkFailed() // No own-channel assembly map means unknown installation.
	metadata.Assemblies = nil

	// Beta never follows alpha, even when alpha has a higher numeric base.
	write("etc/apk/k2-unlocked.repositories", "https://dev.k2unlocked.org/beta/v2.0.6/armv7/Packages.adb\n")
	write("etc/k2-unlocked/firmware-version", "5.7.0-beta.1\n")
	alphaNewID = put("alpha", "5.9.0-alpha.1")
	betaNewID = put("beta", "5.8.0-beta.1")
	check(betaNewID)
	files[alphaURL+".sig"] = "bad alpha signature"
	check(betaNewID) // Not an eligible channel; must not fetch or validate it.
	if _, err = p.selectedFirmware(ctx, firmwareRequest{ID: alphaNewID}); err == nil {
		t.Fatal("accepted beta-to-alpha")
	}
	delete(files, betaURL)
	checkFailed() // Beta's own channel keeps its ordinary 404 behavior.
	betaNewID = put("beta", "5.8.0-beta.1")
	write("etc/k2-unlocked/firmware-version", "5.6.0\n")
	write("etc/apk/k2-unlocked.repositories", "https://k2unlocked.org/apk/v2/armv7/Packages.adb\n")
	put("stable", "5.6.1")
	check("") // Existing same-base stable package feed remains authoritative.
	if _, err = p.selectedFirmware(ctx, firmwareRequest{ID: betaNewID}); err == nil {
		t.Fatal("accepted stable-to-beta")
	}
	metadata.Platform = "2.0.7"
	exactID := put("stable", "5.6.2")
	check(exactID)

	// The new preference is independent of the installed signed feed and
	// its explicit value survives a new image/channel and service restart.
	get := func(installed, preferred string) {
		t.Helper()
		value, failure := methods["firmware.channel.get"](ctx, nil)
		if failure != nil || value != (firmwareChannels{installed, preferred}) {
			t.Fatalf("channel get: %v %v", value, failure)
		}
	}
	set := func(channel, wantCode string) {
		t.Helper()
		body := json.RawMessage(fmt.Sprintf(`{"channel":%q}`, channel))
		value, failure := methods["firmware.channel.set"](ctx, body)
		if wantCode != "" {
			if failure == nil || failure.Code != wantCode {
				t.Fatalf("channel set: want %s: %v", wantCode, failure)
			}
			return
		}
		if failure != nil || value.(firmwareChannels).Preferred != channel {
			t.Fatalf("channel set: %v %v", value, failure)
		}
	}
	get("stable", "stable")
	set("unknown", "invalid_params")
	lock, err := p.packageLock()
	if err != nil {
		t.Fatal(err)
	}
	set("alpha", "busy")
	lock.Close()
	p.firmware.set("", "downloading")
	set("alpha", "busy")
	p.firmware.set("", "")

	metadata.Platform = "2.0.6"
	alphaNewID = put("alpha", "5.9.0-alpha.2")
	betaNewID = put("beta", "5.9.0-beta.1")
	put("stable", "5.8.0") // Same stable platform: no full stable upgrade.
	set("alpha", "")
	get("stable", "alpha")
	check(betaNewID) // Beta wins over alpha of the same base.
	alphaNewID = put("alpha", "6.0.0-alpha.1")
	check(alphaNewID)
	if data, err := os.ReadFile(p.repoFile()); err != nil || string(data) != "https://k2unlocked.org/apk/v2/armv7/Packages.adb\n" {
		t.Fatal("preference changed the installed feed", err)
	}
	preferenceRoot, err := p.openFirmwarePreference()
	if err != nil {
		t.Fatal(err)
	}
	defer preferenceRoot.Close()
	chosen, err = p.selectedFirmware(ctx, firmwareRequest{ID: alphaNewID})
	if err != nil {
		t.Fatal(err)
	}
	if err = chosen.stage(ctx, preferenceRoot); err != nil {
		t.Fatal(err)
	}
	p.firmware.set(alphaNewID, "staged")
	set("beta", "")
	get("stable", "beta")
	check(betaNewID)
	if _, err := preferenceRoot.Lstat(firmwareFolder); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("stale stage retained", err)
	}
	if _, err := p.selectedFirmware(ctx, firmwareRequest{ID: alphaNewID}); err == nil {
		t.Fatal("accepted now-ineligible signed alpha")
	}
	if value, failure := methods["firmware.status"](ctx, nil); failure != nil ||
		value != (firmwareProgress{Installed: "stable", Preferred: "beta"}) {
		t.Fatal("old staged status survived preference change", value, failure)
	}

	// A pending trial or unknown file must never be invalidated.
	chosen, err = p.selectedFirmware(ctx, firmwareRequest{ID: betaNewID})
	if err != nil {
		t.Fatal(err)
	}
	if err = chosen.stage(ctx, preferenceRoot); err != nil {
		t.Fatal(err)
	}
	for _, unexpected := range []string{"pending.json", "previous-writable.ext4", "unrecognized"} {
		path := firmwareFolder + "/" + unexpected
		if err = preferenceRoot.WriteFile(path, []byte("preserve"), 0600); err != nil {
			t.Fatal(err)
		}
		set("stable", "busy")
		get("stable", "beta")
		if data, err := preferenceRoot.ReadFile(path); err != nil || string(data) != "preserve" {
			t.Fatal("changed recovery artifact", err)
		}
		if err = preferenceRoot.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	set("stable", "")
	check("")
	set("alpha", "")
	// Explicit tester preference is unchanged by a replaced installed image.
	write("etc/apk/k2-unlocked.repositories", "https://dev.k2unlocked.org/beta/v2.0.6/armv7/Packages.adb\n")
	write("etc/k2-unlocked/firmware-version", "5.9.0-beta.1\n")
	restarted := platform{etc: p.etc, runtime: t.TempDir(), firmwarePreferenceRoot: p.firmwarePreferenceRoot, endpoints: endpoints}
	if state, err := restarted.firmwareChannelState(); err != nil || state != (firmwareChannels{"beta", "alpha"}) {
		t.Fatal("preference not persistent across full image identity change", state, err)
	}
	check(alphaNewID)
	stableNewID := put("stable", "6.0.0")
	check(stableNewID) // Stable outranks an alpha of the same base and changes channel.
	set("stable", "")
	check(stableNewID)
	put("stable", "5.8.0")
	check("") // Leaving testing never downgrades the installed numeric version.
	// Offline get/set do not fetch release metadata.
	http.DefaultTransport = firmwareTransport(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("offline")
	})
	get("beta", "stable")
	set("beta", "")
	get("beta", "beta")
}
