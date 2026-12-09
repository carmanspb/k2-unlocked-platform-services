package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestExpiredHardwareDraftReleasesService(t *testing.T) {
	p := &platform{hardwareDraft: &hardwareDraft{token: "expired", expires: time.Now().Add(-time.Second)}}
	if p.activeHardwareDraft() != nil || p.hardwareDraft != nil {
		t.Fatal("expired draft was not cleared")
	}
}

func TestHardwarePatchRejectsNullValues(t *testing.T) {
	for _, raw := range []string{"null", "", `"true"`} {
		if _, err := patchEnabled(json.RawMessage(raw)); err == nil {
			t.Errorf("enabled accepted %q", raw)
		}
	}
	for _, raw := range []string{"null", "", `"1"`} {
		if _, err := patchNumber(json.RawMessage(raw)); err == nil {
			t.Errorf("offset accepted %q", raw)
		}
	}
	for _, raw := range []string{"null", "[1, null]", "[null, 2]", "[1]"} {
		if _, err := patchPair(json.RawMessage(raw)); err == nil {
			t.Errorf("mesh bounds accepted %q", raw)
		}
	}
	if value, err := patchEnabled(json.RawMessage("false")); err != nil || value {
		t.Fatalf("false rejected: %v", err)
	}
	if value, err := patchNumber(json.RawMessage("-21")); err != nil || value != -21 {
		t.Fatalf("negative offset rejected: %v", err)
	}
}

const sampleCartographer = `[cartographer]
x_offset: 0
y_offset: -21 # coil
# x_offset: 999

[cartographer scan]
mesh_direction: x
mesh_max_corner_radius: 5

[bed_mesh]
mesh_min: 15, 29
mesh_max: 335, 334
`

func TestCartographerValues(t *testing.T) {
	values, err := cartographerValues([]byte(sampleCartographer))
	if err != nil {
		t.Fatal(err)
	}
	if values["x_offset"] != float64(0) || values["y_offset"] != float64(-21) ||
		!reflect.DeepEqual(values["mesh_min"], []float64{15, 29}) ||
		!reflect.DeepEqual(values["mesh_max"], []float64{335, 334}) {
		t.Fatalf("unexpected Cartographer values: %#v", values)
	}
}

func TestReplaceManagedCartographerConfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, cartographerConfig)
	original := []byte(sampleCartographer)
	if err := os.WriteFile(path, original, 0640); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	updated, err := renderConfigValue(original, "cartographer", "y_offset", "-17")
	if err != nil {
		t.Fatal(err)
	}
	if err := replaceManagedConfig(root, cartographerConfig, original, updated); err != nil {
		t.Fatal(err)
	}
	if err := replaceManagedConfig(root, cartographerConfig, original, []byte("bad")); err == nil {
		t.Fatal("accepted a stale original")
	}
	data, err := os.ReadFile(path)
	if err != nil || !reflect.DeepEqual(data, updated) {
		t.Fatalf("config = %q, %v", data, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0640 {
		t.Fatalf("mode = %v", info.Mode())
	}
}

func TestRenderCartographerValue(t *testing.T) {
	updated, err := renderConfigValue([]byte(sampleCartographer), "cartographer", "x_offset", "-12.5")
	if err != nil {
		t.Fatal(err)
	}
	value, err := configNumber(updated, "cartographer", "x_offset")
	if err != nil || value != -12.5 {
		t.Fatalf("offset = %v, %v", value, err)
	}
	if string(updated) == sampleCartographer || !strings.Contains(string(updated), "mesh_max: 335, 334\n") || !strings.Contains(string(updated), "# x_offset: 999") {
		t.Fatal("unrelated settings changed")
	}
}

func TestDuplicateCartographerValueRejected(t *testing.T) {
	config := []byte(sampleCartographer + "mesh_min: 1, 2\n")
	if _, err := configPair(config, "bed_mesh", "mesh_min"); err == nil {
		t.Fatal("duplicate mesh bounds accepted")
	}
}
