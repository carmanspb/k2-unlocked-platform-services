package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/control"
)

func addTestNotes(t *testing.T, state *packageState, doc string) {
	t.Helper()
	const base = "https://dev.k2unlocked.org/beta/v5/armv7/"
	old := http.DefaultTransport
	http.DefaultTransport = firmwareFiles{base + "release-notes.json": doc}
	defer func() { http.DefaultTransport = old }()
	state.addReleaseNotes(t.Context(), base+indexName, []byte("index"), t.TempDir())
}

func testNotesDoc(entries string) string {
	return fmt.Sprintf(`{"index_sha256":"%x","packages":[%s]}`, sha256.Sum256([]byte("index")), entries)
}

func TestPackageNotesExactProposalsOnly(t *testing.T) {
	p := platform{runtime: t.TempDir(), etc: t.TempDir()}
	if err := os.MkdirAll(p.packageDir(), 0700); err != nil {
		t.Fatal(err)
	}
	s := packageState{Packages: []packageChange{
		{Name: "k2-system", Installed: "1-r0", Version: "2-r0"},
		{Name: "k2-camera", Version: "3-r0"},
	}}
	addTestNotes(t, &s, testNotesDoc(`
		{"name":"k2-system","version":"2-r0","notes":"Updated\nservice"},
		{"name":"k2-system","version":"1-r0","notes":"Old version"},
		{"name":"k2-camera","version":"3-r1","notes":"Wrong revision"},
		{"name":"other","version":"3-r0","notes":"Not proposed"}`))
	if err := p.savePackages(s); err != nil {
		t.Fatal(err)
	}
	status, err := p.packageStatus(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	items := status.(packageState).Packages
	if len(items) != 2 || items[0].Notes != "Updated\nservice" || items[1].Notes != "" {
		t.Fatalf("unexpected saved notes: %+v", items)
	}
	plan, _ := json.Marshal(installItems(items))
	if strings.Contains(string(plan), "notes") || items[0].Notes == "" {
		t.Fatal("installation must ignore display text without mutating status")
	}
}

func TestPackageNotesInvalidOrStale(t *testing.T) {
	const entry = `{"name":"k2-system","version":"2-r0","notes":"Text"}`
	for _, doc := range []string{
		"", "{", testNotesDoc(entry) + strings.Repeat(" ", 256<<10),
		strings.Replace(testNotesDoc(entry), "index_sha256", "other", 1),
		strings.Replace(testNotesDoc(entry), fmt.Sprintf("%x", sha256.Sum256([]byte("index"))), strings.Repeat("0", 64), 1),
		testNotesDoc(entry + "," + entry),
		testNotesDoc(strings.Replace(entry, "Text", strings.Repeat("x", 1025), 1)),
		testNotesDoc(strings.Replace(entry, "Text", `Bad\u0000text`, 1)),
		testNotesDoc(strings.Replace(entry, "Text", "\xff", 1)),
	} {
		s := packageState{Packages: []packageChange{{Name: "k2-system", Version: "2-r0"}}}
		addTestNotes(t, &s, doc)
		if s.Packages[0].Notes != "" {
			t.Fatal("invalid notes were accepted")
		}
	}
}

func TestPackageNotesResponseLimit(t *testing.T) {
	s := packageState{ID: strings.Repeat("a", 64)}
	var entries []string
	for i := 0; i < 96; i++ {
		name := fmt.Sprintf("k2-%03d%s", i, strings.Repeat("a", 122))
		version := strings.Repeat("2", 128)
		s.Packages = append(s.Packages, packageChange{Name: name, Version: version, Installed: strings.Repeat("1", 128)})
		entries = append(entries, fmt.Sprintf(`{"name":"%s","version":"%s","notes":"%s"}`, name, version, strings.Repeat("&", 1024)))
	}
	addTestNotes(t, &s, testNotesDoc(strings.Join(entries, ",")))
	s.Job, s.Result = strings.Repeat("x", 26), "Could not start the package update."
	wire, err := json.Marshal(control.Response{Result: s})
	if err != nil || len(wire) >= control.ResponseLimit || s.Packages[0].Notes == "" || s.Packages[95].Notes != "" {
		t.Fatalf("unexpected response size: %d, %v", len(wire), err)
	}
}

func TestSharedReleaseMatchesOnlyProposedVersions(t *testing.T) {
	s := packageState{Packages: []packageChange{
		{Name: "k2-system", Version: "2-r0"}, {Name: "k2-network", Version: "3-r0"},
		{Name: "k2-data-layout", Version: "4-r1"},
	}}
	before, _ := json.Marshal(s.Packages)
	release := packageRelease{Repository: "carmanspb/k2-unlocked-platform-services", Tag: "v2.1.0", Notes: strings.Repeat("a", 3000),
		Packages: []packageTarget{{"k2-system", "2-r0"}, {"k2-network", "3-r0"}, {"k2-data-layout", "4-r0"}, {"k2-print-watch", "1-r0"}}}
	doc := func(entries ...packageRelease) string {
		data, _ := json.Marshal(map[string]any{"index_sha256": fmt.Sprintf("%x", sha256.Sum256([]byte("index"))), "releases": entries})
		return string(data)
	}
	addTestNotes(t, &s, doc(release))
	after, _ := json.Marshal(s.Packages)
	if string(before) != string(after) || len(s.Releases) != 1 || s.Releases[0].Notes != release.Notes || len(s.Releases[0].Packages) != 2 {
		t.Fatal("incorrect group or changed transaction")
	}
	s.Releases = nil
	addTestNotes(t, &s, doc(release, release))
	if len(s.Releases) != 0 {
		t.Fatal("ambiguous groups accepted")
	}
	s.matchReleases([]packageRelease{release}, nil, 100)
	if len(s.Releases) != 0 {
		t.Fatal("response budget exceeded")
	}
}
