package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPrintWatchProvisioningRemovesRetiredSettings(t *testing.T) {
	for _, test := range []struct{ format, threshold, want string }{
		{"cfg", "0.81", "0.81"}, {"json", "0.81", "0.81"},
		{"cfg", "0.75", "0.67"}, {"json", "0.75", "0.75"},
	} {
		t.Run(test.format+"-"+test.threshold, func(t *testing.T) {
			f := newVersionFixture(t)
			for _, root := range []*os.Root{f.defaults, f.target} {
				if err := root.MkdirAll("k2-unlocked-services", 0770); err != nil {
					t.Fatal(err)
				}
			}
			if err := f.defaults.MkdirAll("print-watch", 0755); err != nil {
				t.Fatal(err)
			}
			defaults := "[print_watch]\nenabled=false\nfailed_print_threshold=0.67\n"
			writeConfig(t, f.defaults, "print-watch/print-watch.cfg", defaults)
			old := "[print_watch]\n# user tuning\nenabled=true\nfailed_print_threshold=0.81\nfailed_print_threshold_capture_dir=/mnt/UDISK/.k2-unlocked/scratch/print-watch/kept\ncamera_url=http://fixture/jpeg\nfailed_print_camera_url=http://fixture/jpeg\ncapture_dir=/mnt/UDISK/trial\nfailed_print_capture_dir=/mnt/UDISK/print\n"
			if test.format == "json" {
				old = `{"enabled":true,"failed_print_threshold":0.81,"failed_print_threshold_capture_dir":"/mnt/UDISK/.k2-unlocked/scratch/print-watch/kept","camera_url":"http://fixture/jpeg","failed_print_camera_url":"http://fixture/jpeg","capture_dir":"/mnt/UDISK/trial","failed_print_capture_dir":"/mnt/UDISK/print"}`
			}
			old = strings.ReplaceAll(old, "0.81", test.threshold)
			name := "k2-unlocked-services/print-watch.cfg"
			writeConfig(t, f.target, name, old)
			entries := []setting{{Source: "print-watch/print-watch.cfg", Target: name}}
			if err := updateScope(f.defaults, f.target, f.storage, f.state, "K2Plus", "print-watch", entries, false); err != nil {
				t.Fatal(err)
			}
			got, err := f.target.ReadFile(name)
			if err != nil || strings.Contains(string(got), "camera_url") || strings.Contains(string(got), "\ncapture_dir=") || strings.Contains(string(got), `"capture_dir"`) || !strings.Contains(string(got), test.want) || !strings.Contains(string(got), "true") || !strings.Contains(string(got), "/mnt/UDISK/.k2-unlocked/scratch/print-watch/kept") {
				t.Fatalf("settings after cleanup = %s, %v", got, err)
			}
			backups, err := fs.ReadDir(f.backups.FS(), ".")
			if err != nil || len(backups) != 1 {
				t.Fatalf("cleanup backup: %v, %v", backups, err)
			}
			archive := readArchive(t, filepath.Join(f.backups.Name(), backups[0].Name()))
			if string(archive["config/"+name]) != old {
				t.Fatal("cleanup backup did not preserve the replaced config")
			}
			if err := updateScope(f.defaults, f.target, f.storage, f.state, "K2Plus", "print-watch", entries, false); err != nil {
				t.Fatal(err)
			}
			after, _ := f.target.ReadFile(name)
			if string(after) != string(got) {
				t.Fatal("repeated provisioning changed the cleaned config")
			}
		})
	}
}
