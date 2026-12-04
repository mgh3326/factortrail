package board

import "testing"

func TestDisplayNumber(t *testing.T) {
	tests := []struct {
		name, input, currency, kind, want string
	}{
		{"KRW price", "161000.0", "KRW", displayPrice, "161,000"},
		{"USD price", "152.84", "USD", displayPrice, "152.84"},
		{"USD sub-dollar tick", "0.123400", "USD", displayPrice, "0.1234"},
		{"crypto significant digits", "0.000698249", "BTC", displayPrice, "0.000698249"},
		{"share quantity", "10.0", "KRW", displayQuantity, "10"},
		{"crypto quantity", "0.120000", "CRYPTO", displayQuantity, "0.12"},
		{"KRW amount", "1234567.0", "KRW", displayAmount, "1,234,567"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := displayNumber(tt.input, tt.currency, tt.kind); got != tt.want {
				t.Fatalf("displayNumber(%q, %q, %q) = %q, want %q", tt.input, tt.currency, tt.kind, got, tt.want)
			}
		})
	}
}

func TestMoverPercentDisplayHasSignAndTwoDecimals(t *testing.T) {
	if got := pct(-0.0808); got != "-8.08%" {
		t.Fatalf("pct(-0.0808) = %q, want -8.08%%", got)
	}
}
