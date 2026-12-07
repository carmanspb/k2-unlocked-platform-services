package main

import (
	"os"
	"testing"
)

func TestNoStagedProfile(t *testing.T) {
	storage, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer storage.Close()
	got, err := loadProfile(storage)
	if got != nil || err != nil {
		t.Fatalf("no staged profile returned %v, %v", got, err)
	}
	const path = ".k2-unlocked/system/platform/wifi/staged"
	if err := storage.MkdirAll(path, 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := loadProfile(storage); err == nil {
		t.Fatal("accepted a world-readable staging directory")
	}
}

func TestValidateStagedCountry(t *testing.T) {
	profile := map[string][]byte{
		"country": []byte("US\n"), "expected_mac": []byte("00:12:34:56:78:9a\n"),
		"wpa_supplicant.conf": []byte("country=US\n"),
	}
	if err := validateProfile(profile); err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"country=GB\n", "country=US\ncountry=US\n", ""} {
		profile["wpa_supplicant.conf"] = []byte(value)
		if err := validateProfile(profile); err == nil {
			t.Errorf("accepted inconsistent country setting %q", value)
		}
	}
}
