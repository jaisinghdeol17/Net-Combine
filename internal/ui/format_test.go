package ui

import "testing"

func TestFormatMbps(t *testing.T) {
	cases := []struct {
		in   float64
		want string
	}{
		{0, "0 Mbps"},
		{0.04, "0 Mbps"},
		{0.06, "0.1 Mbps"},
		{4.55, "4.5 Mbps"},
		{9.94, "9.9 Mbps"},
		{9.96, "10 Mbps"},
		{77.4, "77 Mbps"},
		{396.9, "397 Mbps"},
	}
	for _, c := range cases {
		if got := formatMbps(c.in); got != c.want {
			t.Errorf("formatMbps(%v) = %q, want %q", c.in, got, c.want)
		}
	}
}
