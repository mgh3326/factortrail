package predictions

import (
	"reflect"
	"testing"
)

// fakeJournalVersionRow stands in for one row of the version SELECT. Only the
// columns the cost rule reads are set; the JSON arrays are empty.
type fakeJournalVersionRow struct {
	source, fee, metadata string
}

func (f fakeJournalVersionRow) Scan(dest ...any) error {
	for i, d := range dest {
		var v any
		switch {
		case i == 3:
			v = f.source
		case i == 13 || i == 14:
			v = "[]"
		case i == 16:
			v = f.fee
		case i == len(dest)-1:
			v = f.metadata
		default:
			continue
		}
		reflect.ValueOf(d).Elem().Set(reflect.ValueOf(v))
	}
	return nil
}

func TestScanTradeJournalCostUnknownRule(t *testing.T) {
	for _, tc := range []struct {
		name string
		row  fakeJournalVersionRow
		want bool
	}{
		{"live without the key, zero fee", fakeJournalVersionRow{"live", "0", "{}"}, true},
		{"live without the key, with fee", fakeJournalVersionRow{"live", "5", `{"regime":"trend"}`}, true},
		{"live with explicit false, zero fee", fakeJournalVersionRow{"live", "0", `{"cost_unknown":false}`}, false},
		{"live with explicit true", fakeJournalVersionRow{"live", "0", `{"cost_unknown":true}`}, true},
		{"manual without the key", fakeJournalVersionRow{"manual", "5", "{}"}, false},
		{"manual with a regime", fakeJournalVersionRow{"manual", "0", `{"regime":"range"}`}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entry, err := scanTradeJournalEntry(tc.row)
			if err != nil {
				t.Fatal(err)
			}
			if entry.CostUnknown != tc.want {
				t.Fatalf("CostUnknown = %t, want %t", entry.CostUnknown, tc.want)
			}
		})
	}
}
