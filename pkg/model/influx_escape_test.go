package models

import "testing"

func TestEscapeInfluxRegex(t *testing.T) {
	cases := map[string]string{
		"Binance":     "Binance",
		"Binance2":    "Binance2",
		"Uniswap.V3":  `Uniswap\.V3`,
		"a/b":         `a\/b`,
		"x|y":         `x\|y`,
		"x|":          `x\|`,
		`x\`:          `x\\`,
		"Curvefi-Eth": "Curvefi-Eth",
	}
	for in, want := range cases {
		if got := escapeInfluxRegex(in); got != want {
			t.Errorf("escapeInfluxRegex(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestInfluxDurationRegex(t *testing.T) {
	for _, s := range []string{"120s", "30s", "5m", "1h", "1d", "1w", "500ms"} {
		if !influxDurationRegex.MatchString(s) {
			t.Errorf("duration %q should be allowed", s)
		}
	}
	for _, s := range []string{"", "1", "s", "1h)", "1h ORDER", "1h--", "-1h", "1.5h"} {
		if influxDurationRegex.MatchString(s) {
			t.Errorf("duration %q should be rejected", s)
		}
	}
}
