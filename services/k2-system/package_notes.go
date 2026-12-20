package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/control"
)

type packageTarget struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

type packageRelease struct {
	Repository string          `json:"repository"`
	Tag        string          `json:"tag"`
	Notes      string          `json:"notes"`
	Packages   []packageTarget `json:"packages"`
}

var releaseRepository = regexp.MustCompile(`^carmanspb/k2-unlocked-[a-z0-9-]{1,96}$`)
var releaseTag = regexp.MustCompile(`^[A-Za-z0-9._+-]{1,96}$`)

// Display text is never part of the reviewed ID or either APK solver comparison.
func installItems(items []packageChange) []packageChange {
	plan := slices.Clone(items)
	for i := range plan {
		plan[i].Notes = ""
	}
	return plan
}

func (s *packageState) addReleaseNotes(ctx context.Context, indexURL string, index []byte, dir string) {
	tmp, err := os.MkdirTemp(dir, "notes-")
	if err != nil {
		return
	}
	defer os.RemoveAll(tmp)
	const name = "release-notes.json"
	path := filepath.Join(tmp, name)
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if download(ctx, strings.TrimSuffix(indexURL, indexName)+name, path, 256<<10) != nil {
		return
	}
	data, err := os.ReadFile(path)
	if err != nil || !utf8.Valid(data) {
		return
	}
	var doc struct {
		Index    string `json:"index_sha256"`
		Packages []struct{ Name, Version, Notes string }
		Releases []packageRelease
	}
	if json.Unmarshal(data, &doc) != nil || doc.Index != fmt.Sprintf("%x", sha256.Sum256(index)) {
		return
	}
	notes := make(map[packageTarget]string)
	for _, item := range doc.Packages {
		key := packageTarget{item.Name, item.Version}
		if _, duplicate := notes[key]; duplicate {
			return
		}
		notes[key] = item.Notes
	}
	// Reserve room for the job ID, a later result, the response envelope and newline.
	base, _ := json.Marshal(control.Response{Result: s})
	remaining := control.ResponseLimit - len(base) - 1024
	remaining = s.matchReleases(doc.Releases, notes, remaining)
	for i, item := range s.Packages {
		text := notes[packageTarget{item.Name, item.Version}]
		if len(text) > 1024 || strings.TrimSpace(text) == "" || strings.ContainsFunc(text, invalidNoteRune) {
			continue
		}
		encoded, _ := json.Marshal(text)
		cost := len(`,"notes":`) + len(encoded)
		if cost <= remaining {
			s.Packages[i].Notes = text
			remaining -= cost
		}
	}
}

func invalidNoteRune(r rune) bool {
	return unicode.IsControl(r) && r != '\n' && r != '\t'
}

// Only send group members in the exact proposed transaction. The transaction
// itself stays flat and independent of this optional display metadata.
func (s *packageState) matchReleases(releases []packageRelease, notes map[packageTarget]string, remaining int) int {
	proposed := make(map[packageTarget]bool)
	for _, item := range s.Packages {
		proposed[packageTarget{item.Name, item.Version}] = true
	}
	seen := make(map[packageTarget]bool)
	var matched []packageRelease
	for _, release := range releases {
		if !releaseRepository.MatchString(release.Repository) || !releaseTag.MatchString(release.Tag) ||
			len(release.Notes) > 8192 || strings.ContainsFunc(release.Notes, invalidNoteRune) {
			continue
		}
		members := release.Packages
		release.Packages = nil
		for _, item := range members {
			if !proposed[item] {
				continue
			}
			if _, single := notes[item]; single || seen[item] {
				return remaining
			}
			seen[item] = true
			release.Packages = append(release.Packages, item)
		}
		if len(release.Packages) > 0 {
			matched = append(matched, release)
		}
	}
	if len(matched) > 0 {
		data, _ := json.Marshal(matched)
		cost := len(`,"releases":`) + len(data)
		if cost <= remaining {
			s.Releases = matched
			remaining -= cost
		}
	}
	return remaining
}
