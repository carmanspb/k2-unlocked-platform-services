package radio

import "testing"

func TestRegulatoryReadback(t *testing.T) {
	for _, test := range []struct {
		output string
		ok     bool
	}{
		{"global\ncountry US: DFS-FCC\nphy#0\ncountry 00: DFS-UNSET\n", true},
		{"global\ncountry US: DFS-FCC\nphy#0 (self-managed)\ncountry 00: DFS-UNSET\n", false},
		{"global\ncountry CA: DFS-FCC\n", false},
		{"phy#0\ncountry US: DFS-FCC\n", false},
	} {
		if got := RegulatoryMatch(test.output, "US"); got != test.ok {
			t.Errorf("RegulatoryMatch(%q) = %v, want %v", test.output, got, test.ok)
		}
	}
}
