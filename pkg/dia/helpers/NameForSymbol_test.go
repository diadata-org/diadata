package helpers

import "testing"

// Nano trades as XNO on Binance and HTX (xnousdt) and as NANO on Gate.io;
// both tickers must resolve to the same name, or NormalizePair refuses the pair.
func TestNameForSymbolNano(t *testing.T) {
	for _, symbol := range []string{"NANO", "XNO"} {
		if got := NameForSymbol(symbol); got != "Nano" {
			t.Errorf("NameForSymbol(%q) = %q, want %q", symbol, got, "Nano")
		}
	}
}
