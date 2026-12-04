package main

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestImportCFSState(t *testing.T) {
	const empty = `{"Material":{"info":[{"uuid":[1,2,3,4,5,6,7,8,9,10,11,12],"list":[{"materialId":"A","state":0}]}]}}`
	const populated = `{"Material":{"info":[
		{"boxID":"T3","uuid":[1,2,3,4,5,6,7,8,9,10,11,12],"list":[
			{"materialId":"A","state":0},
			{"materialId":"D","materialType":" petg ","color":"0c12e1f","brand":" Example ","name":" Red "},
			{"materialId":"E","materialType":"PLA"}
		]},
		{"boxID":"T1","uuid":[0,0,0,0,0,0,0,0,0,0,0,0],"list":[{"materialId":"A","materialType":"PLA"}]}
	]}}`
	for _, tc := range []struct {
		name, stock, existing string
		wantImport            bool
	}{
		{name: "no Creality file"},
		{name: "empty slots", stock: empty},
		{name: "malformed Creality file", stock: "{"},
		{name: "valid slot", stock: populated, wantImport: true},
		{name: "keep existing profiles", stock: populated, existing: "{}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mount := t.TempDir()
			dest := filepath.Join(mount, klipperStateDir, boxStateFile)
			src := filepath.Join(mount, crealityBoxDir, "material_box_info.json")
			for _, dir := range []string{filepath.Dir(dest), filepath.Dir(src)} {
				if err := os.MkdirAll(dir, 0700); err != nil {
					t.Fatal(err)
				}
			}
			for name, body := range map[string]string{dest: tc.existing, src: tc.stock} {
				if body != "" {
					if err := os.WriteFile(name, []byte(body), 0600); err != nil {
						t.Fatal(err)
					}
				}
			}
			root, err := os.OpenRoot(mount)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			for i := 0; i < 2; i++ {
				if err := importCFSState(root); err != nil {
					t.Fatal(err)
				}
			}
			data, err := os.ReadFile(dest)
			switch {
			case tc.wantImport:
				if err != nil {
					t.Fatal(err)
				}
				var imported struct{ Slots map[string]slotProfile }
				if err := json.Unmarshal(data, &imported); err != nil {
					t.Fatal(err)
				}
				want := slotProfile{"PETG", "#C12E1F", "Example", "Red"}
				if len(imported.Slots) != 1 || imported.Slots["0102030405060708090a0b0c:3"] != want {
					t.Fatalf("unexpected profiles: %+v", imported.Slots)
				}
			case tc.existing != "":
				if err != nil || string(data) != tc.existing {
					t.Fatalf("existing profiles changed: %s %v", data, err)
				}
			default:
				if !os.IsNotExist(err) {
					t.Fatalf("expected no state file, got %s %v", data, err)
				}
			}
			if tc.stock != "" {
				original, err := os.ReadFile(src)
				if err != nil || string(original) != tc.stock {
					t.Fatalf("stock file changed: %v", err)
				}
			}
			if tc.wantImport {
				info, err := os.Stat(dest)
				if err != nil || info.Mode().Perm() != fs.FileMode(0660) {
					t.Fatalf("unexpected file permissions: %v %v", info, err)
				}
				if strings.Contains(string(data), "runtime") {
					t.Fatal("imported payload must not set runtime state")
				}
			}
		})
	}
}

func TestImportCFSStateWithoutKlipperLayout(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := importCFSState(root); err != nil {
		t.Fatal(err)
	}
	if _, err := root.Lstat(klipperStateDir); !os.IsNotExist(err) {
		t.Fatalf("optional state directory was created: %v", err)
	}
}
