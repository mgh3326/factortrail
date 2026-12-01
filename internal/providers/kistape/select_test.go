package kistape

import "testing"

func TestSelectTakesTopRankedMirroredSymbols(t *testing.T) {
	candidates := []Candidate{
		{Symbol: "S8", Name: "여덟", Rank: 8},
		{Symbol: "S2", Name: "둘", Rank: 2},
		{Symbol: "S1", Name: "하나", Rank: 1},
		{Symbol: "S5", Name: "다섯", Rank: 5},
		{Symbol: "S7", Name: "일곱", Rank: 7},
		{Symbol: "S3", Name: "셋", Rank: 3},
		{Symbol: "S6", Name: "여섯", Rank: 6},
		{Symbol: "S4", Name: "넷", Rank: 4},
	}
	mirrored := map[string]bool{"S1": true, "S3": true, "S4": true, "S5": true, "S6": true, "S8": true}
	rows := Select(candidates, mirrored, MaxSelection)
	if len(rows) != len(candidates) {
		t.Fatalf("rows = %d, want %d", len(rows), len(candidates))
	}
	for i, want := range []string{"S1", "S2", "S3", "S4", "S5", "S6", "S7", "S8"} {
		if rows[i].Symbol != want || rows[i].Rank != i+1 {
			t.Fatalf("row %d = %+v, want %s rank %d", i, rows[i], want, i+1)
		}
	}
	selected := map[string]bool{}
	for _, row := range rows {
		if row.Selected {
			selected[row.Symbol] = true
			if row.Label != "" {
				t.Errorf("selected row %s label = %q", row.Symbol, row.Label)
			}
		} else if row.Label != LabelNotSubscribed {
			t.Errorf("unselected row %s label = %q", row.Symbol, row.Label)
		}
	}
	for _, symbol := range []string{"S1", "S3", "S4", "S5", "S6"} {
		if !selected[symbol] {
			t.Errorf("%s not selected", symbol)
		}
	}
	for _, symbol := range []string{"S2", "S7", "S8"} {
		if selected[symbol] {
			t.Errorf("%s selected outside the mirror or the top five", symbol)
		}
	}
}

func TestSelectLimitAndEmptyMirror(t *testing.T) {
	candidates := []Candidate{{Symbol: "A", Rank: 1}, {Symbol: "B", Rank: 2}, {Symbol: "C", Rank: 3}}
	rows := Select(candidates, map[string]bool{"A": true, "B": true, "C": true}, 2)
	if !rows[0].Selected || !rows[1].Selected || rows[2].Selected || rows[2].Label != LabelNotSubscribed {
		t.Fatalf("rows = %+v", rows)
	}
	rows = Select(candidates, map[string]bool{}, 5)
	for _, row := range rows {
		if row.Selected || row.Label != LabelNotSubscribed {
			t.Errorf("empty mirror row = %+v", row)
		}
	}
}
