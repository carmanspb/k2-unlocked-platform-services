package main

import (
	"os"

	"testing"
)

func TestConfig(t *testing.T) {
	f, err := os.ReadFile("config.cfg")
	if err != nil {
		t.Fatal(err)
	}

	if got, err := parseSettings(f); err != nil || got != defaults {
		t.Fatalf("packaged settings %+v %v", got, err)
	}
	const header = "[timelapse]\n"
	if got, err := parseSettings([]byte(header + "minimum_duration=2\n")); err != nil || got.interval(100) != 2 {
		t.Fatalf("explicit duration override: %+v %v", got, err)
	}
	c, err := parseSettings([]byte(header + "output_fps=10\nminimum_duration=3\nshort_print_threshold=100\nmedium_print_threshold=200\nshort_print_factor=1\nmedium_print_factor=2\nlong_print_factor=3"))
	if err != nil || c.interval(100) != 3 || c.interval(101) != 2 || c.interval(200) != 3 || c.interval(300) != 4 {
		t.Fatalf("%+v %v", c, err)
	}
	var s stats
	if _, err := s.merge([]byte(`{"virtual_sdcard":{"progress":0.5}}`), c); err != nil || s.Progress != 20 {
		t.Fatal(s, err)
	}
	for _, bad := range []string{"output_fps=0", "output_fps=61", "short_print_factor=-1", "medium_print_threshold=150", "output_fps=9\noutput_fps=10", "long_print_factor=abc", "unknown=2"} {
		if got, err := parseSettings([]byte(header + bad)); err == nil || got != defaults {
			t.Error(bad)
		}
	}
}
