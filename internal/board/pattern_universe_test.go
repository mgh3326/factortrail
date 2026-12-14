package board

import (
	"fmt"
	"testing"
)

func TestSelectPatternUniverseAppliesThresholdOrderingAndCap(t *testing.T) {
	rows := []PatternUniverseRow{
		{Symbol: "LOW", Name: "low", AverageValue: "2999999999.99", Bars: 20},
		{Symbol: "NEW", Name: "new", AverageValue: "9999999999", Bars: 19},
		{Symbol: "BAD", Name: "bad", AverageValue: "not-a-price", Bars: 20},
		{Symbol: "B", Name: "bee", AverageValue: "4000000000", Bars: 20},
		{Symbol: "A", Name: "aye", AverageValue: "4000000000", Bars: 20},
		{Symbol: "EDGE", Name: "edge", AverageValue: "3000000000", Bars: 20},
	}
	got := selectPatternUniverse(rows, "kr")
	if len(got) != 3 || got[0].Symbol != "A" || got[1].Symbol != "B" || got[2].Symbol != "EDGE" {
		t.Fatalf("selection = %+v", got)
	}
	if got[0].Name != "aye" {
		t.Errorf("name was not carried: %+v", got[0])
	}
}

func TestSelectPatternUniverseCapsEachMarket(t *testing.T) {
	rows := make([]PatternUniverseRow, 0, 605)
	for i := 0; i < 605; i++ {
		rows = append(rows, PatternUniverseRow{Symbol: fmt.Sprintf("%06d", i), AverageValue: fmt.Sprintf("%d", 3000000000+i), Bars: 20})
	}
	if got := selectPatternUniverse(rows, "kr"); len(got) != 600 || got[0].Symbol != "000604" || got[len(got)-1].Symbol != "000005" {
		t.Errorf("KR cap picked %d rows, first/last %+v", len(got), got)
	}
	for i := range rows {
		rows[i].AverageValue = fmt.Sprintf("%d", 50000000+i)
	}
	if got := selectPatternUniverse(rows, "us"); len(got) != 300 || got[0].Symbol != "000604" || got[len(got)-1].Symbol != "000305" {
		t.Errorf("US cap picked %d rows, first/last %+v", len(got), got)
	}
	if got := selectPatternUniverse(rows, "binance"); len(got) != 0 {
		t.Errorf("unsupported market rows = %+v", got)
	}
}
