package board

import (
	"encoding/json"
	"fmt"
	"testing"
)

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
		{"exponent expanded integer", fmt.Sprint(float64(1e6)), "CRYPTO", displayQuantity, "1000000"},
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

func TestDisplayPlanQuantity(t *testing.T) {
	tests := []struct {
		name, market string
		value        *string
		want         string
	}{
		{"US nil", "us", nil, "미제공"},
		{"US empty", "us", new(""), "미제공"},
		{"US integer", "us", new("12"), "12"},
		{"US padded integer", "us", new("12.000"), "12"},
		{"US thousands", "us", new("1500"), "1,500"},
		{"US padded thousands", "us", new("1500.00"), "1,500"},
		{"US fractional share", "us", new("0.5"), "0.5"},
		{"US padded fractional share", "us", new("0.50"), "0.5"},
		{"US grouped fraction", "us", new("1234.5600"), "1,234.56"},
		{"US every decimal digit", "us", new("0.123456789"), "0.123456789"},
		{"US unparseable", "us", new("abc"), "abc"},
		{"US NaN", "us", new("NaN"), "NaN"},
		{"KR rounds whole shares", "kr", new("10.6"), "11"},
		{"crypto keeps current output", "upbit", new("0.12340000"), "0.1234"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := displayPlanQuantity(tt.market, tt.value)
			if got != tt.want {
				input := "<nil>"
				if tt.value != nil {
					input = *tt.value
				}
				t.Fatalf("displayPlanQuantity(%q, %q) = %q, want %q", tt.market, input, got, tt.want)
			}
		})
	}
}

func TestDisplayRawPriceRejectsNonNumericJSON(t *testing.T) {
	for _, raw := range []json.RawMessage{[]byte("null"), []byte("true"), []byte("{}"), []byte("[]")} {
		if got := displayRawPrice("kr", raw); got != "미확인" {
			t.Errorf("displayRawPrice(%s) = %q, want 미확인", raw, got)
		}
	}
	if got := displayRawPrice("kr", json.RawMessage(`"164600"`)); got != "164,600" {
		t.Errorf("displayRawPrice numeric string = %q, want 164,600", got)
	}
}

func TestAddOnEvidenceKeepsNullNumericFieldsUnavailable(t *testing.T) {
	fields := addOnEvidence(map[string]any{"position_qty": nil, "average_cost": nil}, "kr")
	if len(fields) != 2 || fields[0].Value != "미제공" || fields[1].Value != "미제공" {
		t.Fatalf("nil evidence = %+v, want unavailable quantity and price", fields)
	}
}

func TestMoverPercentDisplayHasSignAndTwoDecimals(t *testing.T) {
	if got := pct(-0.0808); got != "-8.08%" {
		t.Fatalf("pct(-0.0808) = %q, want -8.08%%", got)
	}
}
