//go:build apkcontainer

package main

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

// Serve local files through the normal download path in the offline container.
type localFeed struct{}

func (localFeed) RoundTrip(req *http.Request) (*http.Response, error) {
	f, err := os.Open(filepath.Join("/testfeed", filepath.Base(req.URL.Path)))
	if err != nil {
		return nil, err
	}
	return &http.Response{StatusCode: http.StatusOK, Body: f, Header: http.Header{}}, nil
}

func TestDisposableSignedContainer(t *testing.T) {
	if os.Getenv("K2_TEST_CONTAINER") != "1" {
		t.Fatal("run through tests/signed-packages.sh")
	}
	old := http.DefaultTransport
	http.DefaultTransport = localFeed{}
	t.Cleanup(func() { http.DefaultTransport = old })
	p := platform{runtime: t.TempDir(), etc: t.TempDir()}
	if err := os.MkdirAll(filepath.Join(p.etc, "apk"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/test/keys", filepath.Join(p.etc, "apk/keys")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.repoFile(), []byte("https://k2unlocked.org/apk/v1/armv7/Packages.adb\n"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	state, err := p.checkPackages(ctx)
	if err != nil {
		t.Fatal(err)
	}
	s := state.(packageState)
	if len(s.Packages) != 13 {
		t.Fatal(s)
	}
	for _, feed := range []string{
		"https://dev.k2unlocked.org/alpha/v2.0.4-alpha.1/armv7/Packages.adb",
		"https://dev.k2unlocked.org/beta/v2.0.5-beta.1/armv7/Packages.adb",
		"https://dev.k2unlocked.org/alpha/v2/armv7/Packages.adb",
		"https://k2unlocked.org/apk/v1/armv7/Packages.adb",
	} {
		if err := os.WriteFile(p.repoFile(), []byte(feed+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		result, err := p.checkPackages(ctx)
		if err != nil || len(result.(packageState).Packages) != 13 {
			t.Fatal(feed, result, err)
		}
		s = result.(packageState)
	}
	index, err := os.ReadFile("/testfeed/Packages.adb")
	if err != nil {
		t.Fatal(err)
	}
	doc := fmt.Sprintf(`{"index_sha256":"%x","packages":[{"name":"k2-system","version":"2-r0","notes":"Updated service"}],"releases":[{"repository":"carmanspb/k2-unlocked-platform-services","tag":"v2.0.0","notes":"Shared changes","packages":[{"name":"k2-new-1","version":"1-r0"},{"name":"k2-new-2","version":"1-r0"}]}]}`, sha256.Sum256(index))
	if err := os.WriteFile("/testfeed/release-notes.json", []byte(doc), 0600); err != nil {
		t.Fatal(err)
	}
	refreshed, err := p.checkPackages(ctx)
	if err != nil || refreshed.(packageState).ID != s.ID {
		t.Fatal("notes changed the reviewed transaction", err)
	}
	s, err = p.readPackages()
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, item := range s.Packages {
		if item.Name == "k2-system" && item.Notes == "Updated service" {
			found = true
		}
	}
	if len(s.Releases) != 1 || len(s.Releases[0].Packages) != 2 {
		t.Fatal("missing shared release")
	}
	if !found {
		t.Fatal("missing notes for k2-system")
	}
	dir := t.TempDir()
	if err = p.stagePackages(ctx, s, dir); err != nil {
		t.Fatal(err)
	}
	if !p.packageSpace(ctx, dir, s.Packages) {
		t.Fatal("storage")
	}
	if err = p.commitK2(ctx, dir, s.Packages); err != nil {
		t.Fatal(err)
	}
	if !installedVersions(s.Packages) {
		t.Fatal("installed versions")
	}
	next, err := p.checkPackages(ctx)
	if err != nil || next.(packageState).ID != "" {
		t.Fatal("post install", next, err)
	}
	if err := os.WriteFile("/testfeed/Packages.adb", []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = p.checkPackages(ctx); err == nil {
		t.Fatal("accepted corrupt index")
	}
}
