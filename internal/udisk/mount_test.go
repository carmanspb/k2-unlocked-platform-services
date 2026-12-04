package udisk

import (
	"strings"
	"testing"
)

func TestVerifyMountInfo(t *testing.T) {
	const row = "55 3 179:14 / /mnt/UDISK rw,nosuid shared:2 - ext4 /dev/mmcblk0p14 rw,relatime\n"
	for _, tc := range []struct {
		name string
		text string
		id   string
		ok   bool
	}{
		{"full writable mount", row, "55", true},
		{"different mounted descriptor", row, "50", false},
		{"root filesystem fallback", strings.Replace(row, "/mnt/UDISK", "/", 1), "55", false},
		{"bound subdirectory", strings.Replace(row, " / /mnt", " /subdir /mnt", 1), "55", false},
		{"read-only bind", strings.Replace(row, "rw,nosuid", "ro,nosuid", 1), "55", false},
		{"read-only filesystem", strings.Replace(row, "rw,relatime", "ro,relatime", 1), "55", false},
		{"wrong filesystem", strings.Replace(row, "ext4", "tmpfs", 1), "55", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := verifyMountInfo(strings.NewReader(tc.text), tc.id, Mount); (err == nil) != tc.ok {
				t.Fatalf("verifyMountInfo returned %v, want success %v", err, tc.ok)
			}
		})
	}
}
