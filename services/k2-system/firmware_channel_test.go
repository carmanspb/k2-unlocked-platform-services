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
		promote, want, bad        bool
	}{
		{"alpha", "5.7.0-alpha.1", "5.7.0-alpha.2", false, true, false},
		{"beta", "5.7.0-beta.1", "5.7.0-beta.2", false, true, false},
		{"alpha", "5.7.0-alpha.2", "5.7.0-beta.1", false, false, true},
		{"alpha", "5.7.0-alpha.2", "5.7.0-beta.1", true, true, false},
		{"alpha", "5.8.0-alpha.1", "5.7.0-beta.5", true, false, false},
		{"alpha", "5.7.0-alpha.2", "5.7.0-alpha.3", true, false, true},
		{"alpha", "5.7.0-alpha.2", "5.7.0", true, false, true},
		{"beta", "5.7.0-beta.1", "5.7.0-alpha.5", false, false, true},
		{"beta", "5.7.0-beta.1", "5.7.0-beta.2", true, false, true},
		{"stable", "5.6.0", "5.7.0-beta.1", true, false, true},
		{"stable", "5.6.0", "5.7.0-beta.1", false, false, true},
		{"stable", "5.6.0", "5.7.0", false, false, false},
		{"stable", "5.7.0-beta.1", "5.7.0", false, false, true},
		{"alpha", "5.6.0", "5.7.0-alpha.1", false, false, true},
		{"alpha", "5.6.0", "5.7.0-beta.1", true, false, true},
		{"beta", "5.7.0-beta.2", "5.7.0-beta.1", false, false, false},
	} {
		r := firmwareRelease{Version: tc.target, Platform: "2.0.6", Kernel: "6.18-k2", Firmware: strings.Repeat("a", 64), Installer: strings.Repeat("b", 64)}
		offer, err := r.offerFor(tc.source, tc.installed, "2.0.6", "6.18-k2", "", tc.promote)
		if (offer != nil) != tc.want || (err != nil) != tc.bad || (offer != nil && offer.PromoteToBeta != tc.promote) {
			t.Fatalf("%+v: %v %v", tc, offer, err)
		}
	}
}

// Exercise signed normal/promotion metadata, public API checks/admission,
// stage payload hash verification and the same selection recheck used before
// handoff. Temporary storage never mounts a device or invokes kexec.
func TestSignedAlphaBetaPromotion(t *testing.T) {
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
		url := "https://k2unlocked.org/firmware/" + channel + "/latest.json"
		if channel == "stable" {
			url = "https://k2unlocked.org/firmware/latest.json"
		}
		files[url], files[url+".sig"] = string(raw), string(sig)
		assets := "https://github.com/carmanspb/k2-unlocked/releases/download/v" + version + "/"
		files[assets+"k2-unlocked-v"+version+".zip"], files[assets+"updater.cpio.gz"] = "zip", "ram"
		return hash(string(raw))
	}
	alphaID := put("alpha", "5.7.0-alpha.2")
	betaID := put("beta", "5.7.0-beta.1")
	old := http.DefaultTransport
	http.DefaultTransport = files
	t.Cleanup(func() { http.DefaultTransport = old })
	p := platform{etc: filepath.Join(base, "etc"), runtime: t.TempDir()}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"result":{"status":{"motor_control":{"motor_ready":true},"webhooks":{"state":"ready"},"print_stats":{"state":"standby"},"idle_timeout":{"state":"Ready"},"filament_switch_sensor filament_sensor":{"filament_detected":false}}}}`)
	}))
	defer srv.Close()
	p.moonraker = srv.URL
	methods := map[string]method{}
	p.register(methods)
	ctx := t.Context()
	for name, want := range map[string]string{"firmware.check": alphaID, "firmware.check_beta": betaID} {
		value, failure := methods[name](ctx, nil)
		if failure != nil {
			t.Fatal(name, failure)
		}
		state := value.(map[string]any)
		offer := state["release"].(*firmwareOffer)
		if !state["can_promote_to_beta"].(bool) || offer == nil || offer.ID != want || offer.PromoteToBeta != (name == "firmware.check_beta") {
			t.Fatal(name, state)
		}
	}
	for _, tc := range []struct {
		id      string
		promote bool
		code    string
	}{
		{betaID, false, "stale"},
		{alphaID, true, "stale"},
		{betaID, true, "storage"}, // selection admitted; no physical mount in this host test
	} {
		for _, methodName := range []string{"firmware.stage", "firmware.install"} {
			var raw []byte
			if methodName == "firmware.install" {
				raw, _ = json.Marshal(installRequest{ID: tc.id, Confirmed: true, PromoteToBeta: tc.promote})
			} else {
				raw, _ = json.Marshal(firmwareRequest{ID: tc.id, PromoteToBeta: tc.promote})
			}
			_, failure := methods[methodName](ctx, raw)
			if failure == nil || failure.Code != tc.code {
				t.Fatalf("%s %+v: %v", methodName, tc, failure)
			}
		}
	}
	req := firmwareRequest{ID: betaID, PromoteToBeta: true}
	chosen, err := p.selectedFirmware(ctx, req)
	if err != nil || chosen.offer == nil || !chosen.offer.PromoteToBeta {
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
	// After a successful signed download, explicit selection remains bound
	// to the same metadata. No feed rewrite occurs before the new slot boots.
	if _, err = p.selectedFirmware(ctx, req); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(p.repoFile()); err != nil || string(data) != alphaFeed {
		t.Fatal("changed source feed", err)
	}
	put("beta", "5.7.0-beta.2")
	if _, err = p.selectedFirmware(ctx, req); err == nil {
		t.Fatal("accepted superseded promotion")
	}
	req.ID = put("beta", "5.7.0-beta.3")
	write("etc/apk/k2-unlocked.repositories", "https://k2unlocked.org/apk/v2/armv7/Packages.adb\n")
	if _, err = p.selectedFirmware(ctx, req); err == nil {
		t.Fatal("accepted stable-to-beta promotion")
	}
	write("etc/apk/k2-unlocked.repositories", alphaFeed)
	write("etc/k2-unlocked/firmware-version", "5.8.0-alpha.1\n")
	if _, err = p.selectedFirmware(ctx, req); err == nil {
		t.Fatal("accepted downgrade")
	}
	write("etc/k2-unlocked/firmware-version", "5.6.0\n")
	write("etc/apk/k2-unlocked.repositories", "https://k2unlocked.org/apk/v2/armv7/Packages.adb\n")
	put("stable", "5.6.1")
	value, failure := methods["firmware.check"](ctx, nil)
	if failure != nil || value.(map[string]any)["release"].(*firmwareOffer) != nil {
		t.Fatal("same stable base refresh offered", value, failure)
	}
	metadata.Platform = "2.0.7"
	exactID := put("stable", "5.6.2")
	value, failure = methods["firmware.check"](ctx, nil)
	if failure != nil || value.(map[string]any)["release"].(*firmwareOffer).ID != exactID {
		t.Fatal("exact platform upgrade not offered", value, failure)
	}
	if _, failure = methods["firmware.check_beta"](ctx, nil); failure == nil {
		t.Fatal("stable promotion check accepted")
	}

}
