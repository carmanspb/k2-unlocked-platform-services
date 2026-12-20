package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/control"
)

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
	}
	if json.Unmarshal(data, &doc) != nil || doc.Index != fmt.Sprintf("%x", sha256.Sum256(index)) {
		return
	}
	type target struct{ name, version string }
	notes := make(map[target]string)
	for _, item := range doc.Packages {
		key := target{item.Name, item.Version}
		if _, duplicate := notes[key]; duplicate {
			return
		}
		notes[key] = item.Notes
	}
	// Reserve room for the job ID, a later result, the response envelope and newline.
	base, _ := json.Marshal(control.Response{Result: s})
	remaining := control.ResponseLimit - len(base) - 1024
	for i, item := range s.Packages {
		text := notes[target{item.Name, item.Version}]
		if len(text) > 1024 || strings.TrimSpace(text) == "" || strings.ContainsFunc(text, func(r rune) bool {
			return unicode.IsControl(r) && r != '\n' && r != '\t'
		}) {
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
