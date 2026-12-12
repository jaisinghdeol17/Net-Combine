package netwin

import "testing"

func TestIsNetCombineProfileName(t *testing.T) {
	cases := []struct {
		name     string
		wantAny  bool
		wantNum  bool
	}{
		{"NetCombine", true, false},
		{"netcombine", true, false},
		{"NetCombine 2", true, true},
		{"NetCombine 9", true, true},
		{"NetCombine 12", true, true},
		{"NetCombine ", true, false},
		{"NetCombine Legacy", true, true},
		{"netcombine legacy ", true, true},
		{"NetCombine Pro", false, false},
		{"Samsung s25", false, false},
		{"Wi-Fi", false, false},
	}
	for _, tc := range cases {
		if got := isNetCombineProfileName(tc.name); got != tc.wantAny {
			t.Errorf("isNetCombineProfileName(%q) = %v, want %v", tc.name, got, tc.wantAny)
		}
		if got := isNumberedNetCombineName(tc.name); got != tc.wantNum {
			t.Errorf("isNumberedNetCombineName(%q) = %v, want %v", tc.name, got, tc.wantNum)
		}
	}
}
