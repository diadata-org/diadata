package models

import "testing"

func TestEscapeInfluxString(t *testing.T) {
	cases := map[string]string{
		"Binance":            "Binance",
		`x\`:                 `x\\`,
		`x' OR '1'='1`:       `x\' OR \'1\'=\'1`,
		`a\' and b`:          `a\\\' and b`,
		"0xA0b86991c6218b36": "0xA0b86991c6218b36",
	}
	for in, want := range cases {
		if got := escapeInfluxString(in); got != want {
			t.Errorf("escapeInfluxString(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFilterScales(t *testing.T) {
	for _, s := range []string{"5m", "30m", "1h", "4h", "1d", "1w"} {
		if !filterScales[s] {
			t.Errorf("scale %q should be allowed", s)
		}
	}
	for _, s := range []string{"1d xx", "1d LIMIT 1", "1d.dummy", "..filters", "1d--", "2h"} {
		if filterScales[s] {
			t.Errorf("scale %q should be rejected", s)
		}
	}
}
