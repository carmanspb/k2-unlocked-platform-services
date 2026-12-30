package main

import (
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func testUpdateEndpoints() updateEndpoints {
	return updateEndpoints{
		apkStable:      "https://stable.example.test/apks",
		apkAlpha:       "https://alpha.example.test/packages",
		apkBeta:        "https://beta.example.test/packages",
		firmwareStable: "https://stable.example.test/metadata/latest.json",
		firmwareAlpha:  "https://alpha.example.test/metadata/latest.json",
		firmwareBeta:   "https://beta.example.test/metadata/latest.json",
	}
}

func TestUpdateEndpointFlags(t *testing.T) {
	var e updateEndpoints
	fs := flag.NewFlagSet("system", flag.ContinueOnError)
	e.flags(fs)
	if err := fs.Parse(nil); err != nil || e != defaultUpdateEndpoints() || e.validate() != nil {
		t.Fatal("legacy startup defaults", e, err)
	}
	if e.firmwareURL("stable") != "https://k2unlocked.org/firmware/latest.json" ||
		e.firmwareURL("alpha") != "https://dev.k2unlocked.org/firmware/alpha/latest.json" ||
		e.firmwareURL("beta") != "https://dev.k2unlocked.org/firmware/beta/latest.json" {
		t.Fatal("unexpected distribution endpoints", e)
	}
	custom := testUpdateEndpoints()
	if err := fs.Parse(custom.args()); err != nil || e != custom || e.validate() != nil {
		t.Fatal("worker did not retain configured endpoints", e, err)
	}
	for _, malformed := range []string{
		"http://example.test", "https://user@example.test", "https://example.test/path/",
		"https://example.test/a/../b", "https://example.test/%2f", "https://example.test/?q=x",
		"https://example.test/#fragment", "https://example.test/a b",
	} {
		bad := custom
		bad.apkAlpha = malformed
		if bad.validate() == nil {
			t.Fatal("accepted invalid endpoint", malformed)
		}
	}
	bad := custom
	bad.apkStable = custom.apkAlpha
	if bad.validate() == nil {
		t.Fatal("ambiguous channel routes")
	}
}

func TestConfiguredFeedPreservesImageIdentity(t *testing.T) {
	e := testUpdateEndpoints()
	p := platform{etc: t.TempDir(), endpoints: e}
	if err := os.MkdirAll(filepath.Dir(p.repoFile()), 0700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ input, channel, expected string }{
		{"https://k2unlocked.org/apk/v2/armv7/Packages.adb", "stable", e.apkStable + "/v2/armv7/Packages.adb"},
		{"https://dev.k2unlocked.org/alpha/v2/armv7/Packages.adb", "alpha", e.apkAlpha + "/v2/armv7/Packages.adb"},
		{"https://dev.k2unlocked.org/beta/v2.0.7-beta.1/armv7/Packages.adb", "beta", e.apkBeta + "/v2.0.7-beta.1/armv7/Packages.adb"},
		{e.apkAlpha + "/v2.0.7-alpha.1/armv7/Packages.adb", "alpha", e.apkAlpha + "/v2.0.7-alpha.1/armv7/Packages.adb"},
		{e.apkStable + "/v2.0.7/armv7/Packages.adb", "", ""},
		{"https://alpha.example.test.evil/packages/v2/armv7/Packages.adb", "", ""},
		{e.apkAlpha + "/v2/armv7/Packages.adb?x=1", "", ""},
	} {
		if err := os.WriteFile(p.repoFile(), []byte(tc.input+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		got, err := p.feed()
		if tc.expected == "" {
			if err == nil {
				t.Fatal("accepted", tc.input)
			}
			continue
		}
		channel, _ := e.installedFeed(got)
		if err != nil || got != tc.expected || channel != tc.channel {
			t.Fatal(tc, got, channel, err)
		}
		if data, err := os.ReadFile(p.repoFile()); err != nil || string(data) != tc.input+"\n" {
			t.Fatal("rewrote installed repository", err)
		}
	}
}

func TestOpenRCUpdateEndpointSettings(t *testing.T) {
	for _, tc := range []struct {
		name string
		env  []string
		want updateEndpoints
	}{
		{"legacy conf", nil, defaultUpdateEndpoints()},
		{"explicit conf", []string{
			"apk_stable_base_url=https://stable.example.test/apks",
			"apk_alpha_base_url=https://alpha.example.test/packages",
			"apk_beta_base_url=https://beta.example.test/packages",
			"firmware_stable_url=https://stable.example.test/metadata/latest.json",
			"firmware_alpha_url=https://alpha.example.test/metadata/latest.json",
			"firmware_beta_url=https://beta.example.test/metadata/latest.json",
		}, testUpdateEndpoints()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Source the real service definition, without invoking OpenRC or
			// any service lifecycle functions.
			cmd := exec.Command("sh", "-c", `. ../../openrc/k2-system/init; printf '%s' "$command_args"`)
			cmd.Env = append([]string{"PATH=/usr/bin:/bin"}, tc.env...)
			data, err := cmd.Output()
			if err != nil {
				t.Fatal(err)
			}
			var e updateEndpoints
			fs := flag.NewFlagSet("system", flag.ContinueOnError)
			e.flags(fs)
			var args []string
			for _, arg := range strings.Fields(string(data)) {
				if strings.HasPrefix(arg, "-apk-") || strings.HasPrefix(arg, "-firmware-") {
					args = append(args, arg)
				}
			}
			if err = fs.Parse(args); err != nil || e != tc.want || e.validate() != nil {
				t.Fatal(e, err)
			}
		})
	}
}
