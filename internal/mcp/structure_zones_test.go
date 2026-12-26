package mcp

import (
	"strconv"
	"testing"
	"time"
)

func TestOrderBlockDetectorTable(t *testing.T) {
	table := []struct {
		name string
		rows [][4]string
		bull []structureZoneOut
		bear []structureZoneOut
	}{
		{
			name: "bullish block forms from bearish bar engulfed by next close",
			rows: [][4]string{
				barRow("10", "11", "8", "9"),
				barRow("9", "12", "8", "10.5"),
			},
			bull: []structureZoneOut{{FormedAt: structStart.Add(2 * time.Hour), ZoneLo: "9", ZoneHi: "10"}},
			bear: []structureZoneOut{},
		},
		{
			name: "bullish block mitigated when a later low enters the zone",
			rows: [][4]string{
				barRow("10", "11", "8", "9"),
				barRow("9", "12", "8", "10.5"),
				barRow("10.5", "11", "9.5", "10"),
			},
			bull: []structureZoneOut{},
			bear: []structureZoneOut{},
		},
		{
			name: "bearish block forms from bullish bar engulfed by next close",
			rows: [][4]string{
				barRow("9", "10", "8", "10"),
				barRow("10", "10.5", "8", "8.5"),
			},
			bull: []structureZoneOut{},
			bear: []structureZoneOut{{FormedAt: structStart.Add(2 * time.Hour), ZoneLo: "9", ZoneHi: "10"}},
		},
		{
			name: "bearish block mitigated when a later high reaches the zone bottom",
			rows: [][4]string{
				barRow("9", "10", "8", "10"),
				barRow("10", "10.5", "8", "8.5"),
				barRow("8.5", "9", "8", "8.8"),
			},
			bull: []structureZoneOut{},
			bear: []structureZoneOut{},
		},
		{
			name: "same colour next close does not engulf",
			rows: [][4]string{
				barRow("10", "11", "8", "9"),
				barRow("9.2", "9.8", "8", "9.5"),
			},
			bull: []structureZoneOut{},
			bear: []structureZoneOut{},
		},
	}
	for _, tc := range table {
		t.Run(tc.name, func(t *testing.T) {
			bars := mustStructureBars(t, structStart, time.Hour, tc.rows...)
			got := testBlocks(testHourly, bars)
			if got.Bullish == nil || got.Bearish == nil {
				t.Fatalf("zones must be empty arrays, got %+v", got)
			}
			if len(got.Bullish) != len(tc.bull) || len(got.Bearish) != len(tc.bear) {
				t.Fatalf("zones = %+v, want bull %+v bear %+v", got, tc.bull, tc.bear)
			}
			for i := range tc.bull {
				if got.Bullish[i] != tc.bull[i] {
					t.Errorf("bull[%d] = %+v, want %+v", i, got.Bullish[i], tc.bull[i])
				}
			}
			for i := range tc.bear {
				if got.Bearish[i] != tc.bear[i] {
					t.Errorf("bear[%d] = %+v, want %+v", i, got.Bearish[i], tc.bear[i])
				}
			}
		})
	}
}

func TestOrderBlocksKeepLastFiveUnmitigatedPerSide(t *testing.T) {
	rows := [][4]string{}
	for k := range 6 {
		b := 10 + k*3
		rows = append(rows,
			barRow(strconv.Itoa(b), strconv.Itoa(b+1), strconv.Itoa(b-1), strconv.Itoa(b-1)),
			barRow(strconv.Itoa(b-1), strconv.Itoa(b+2), strconv.Itoa(b-1)+".5", strconv.Itoa(b+1)),
		)
	}
	bars := mustStructureBars(t, structStart, time.Hour, rows...)
	got := testBlocks(testHourly, bars)
	if len(got.Bullish) != 5 || len(got.Bearish) != 0 {
		t.Fatalf("bull=%+v bear=%+v", got.Bullish, got.Bearish)
	}
	if got.Bullish[0].ZoneLo != "12" || got.Bullish[0].ZoneHi != "13" || !got.Bullish[0].FormedAt.Equal(structStart.Add(4*time.Hour)) {
		t.Errorf("oldest kept = %+v", got.Bullish[0])
	}
	if got.Bullish[4].ZoneLo != "24" || got.Bullish[4].ZoneHi != "25" || !got.Bullish[4].FormedAt.Equal(structStart.Add(12*time.Hour)) {
		t.Errorf("newest kept = %+v", got.Bullish[4])
	}
}

func TestGapDetectorTable(t *testing.T) {
	table := []struct {
		name string
		rows [][4]string
		bull []structureZoneOut
		bear []structureZoneOut
	}{
		{
			name: "bullish gap forms when low is above two bars ago high",
			rows: [][4]string{
				barRow("8", "10", "7", "9"),
				barRow("9", "10.5", "8", "9.5"),
				barRow("10.5", "13", "12", "12.5"),
			},
			bull: []structureZoneOut{{FormedAt: structStart.Add(3 * time.Hour), ZoneLo: "10", ZoneHi: "12"}},
			bear: []structureZoneOut{},
		},
		{
			name: "bullish gap mitigated when later low trades into the zone",
			rows: [][4]string{
				barRow("8", "10", "7", "9"),
				barRow("9", "10.5", "8", "9.5"),
				barRow("10.5", "13", "12", "12.5"),
				barRow("10.5", "13", "10", "10.5"),
			},
			bull: []structureZoneOut{},
			bear: []structureZoneOut{},
		},
		{
			name: "bullish gap edge touch mitigates",
			rows: [][4]string{
				barRow("8", "10", "7", "9"),
				barRow("9", "12", "8", "9.5"),
				barRow("10.5", "13", "12", "12.5"),
				barRow("12", "13", "12", "12.5"),
			},
			bull: []structureZoneOut{},
			bear: []structureZoneOut{},
		},
		{
			name: "bearish gap forms when high is below two bars ago low",
			rows: [][4]string{
				barRow("12", "13", "10", "11"),
				barRow("10", "11", "9.5", "10.5"),
				barRow("7.5", "8", "7", "8.5"),
			},
			bull: []structureZoneOut{},
			bear: []structureZoneOut{{FormedAt: structStart.Add(3 * time.Hour), ZoneLo: "8", ZoneHi: "10"}},
		},
		{
			name: "bearish gap mitigated when later high trades into the zone",
			rows: [][4]string{
				barRow("12", "13", "10", "11"),
				barRow("10", "11", "8", "10.5"),
				barRow("7.5", "8", "7", "8.5"),
				barRow("8", "8.5", "7.5", "8.2"),
			},
			bull: []structureZoneOut{},
			bear: []structureZoneOut{},
		},
	}
	for _, tc := range table {
		t.Run(tc.name, func(t *testing.T) {
			bars := mustStructureBars(t, structStart, time.Hour, tc.rows...)
			got := testGaps(testHourly, bars)
			if got.Bullish == nil || got.Bearish == nil {
				t.Fatalf("zones must be empty arrays, got %+v", got)
			}
			if len(got.Bullish) != len(tc.bull) || len(got.Bearish) != len(tc.bear) {
				t.Fatalf("gaps = %+v, want bull %+v bear %+v", got, tc.bull, tc.bear)
			}
			for i := range tc.bull {
				if got.Bullish[i] != tc.bull[i] {
					t.Errorf("bull[%d] = %+v, want %+v", i, got.Bullish[i], tc.bull[i])
				}
			}
			for i := range tc.bear {
				if got.Bearish[i] != tc.bear[i] {
					t.Errorf("bear[%d] = %+v, want %+v", i, got.Bearish[i], tc.bear[i])
				}
			}
		})
	}
}

func TestGapsKeepLastFiveUnmitigatedPerSide(t *testing.T) {
	rows := [][4]string{}
	for i := range 11 {
		low := 20 + i*2
		rows = append(rows, barRow(strconv.Itoa(low), strconv.Itoa(low+1), strconv.Itoa(low), strconv.Itoa(low+1)))
	}
	bars := mustStructureBars(t, structStart, time.Hour, rows...)
	got := testGaps(testHourly, bars)
	if len(got.Bullish) != 5 || len(got.Bearish) != 0 {
		t.Fatalf("bull=%+v bear=%+v", got.Bullish, got.Bearish)
	}
	if got.Bullish[0].ZoneLo != "29" || got.Bullish[0].ZoneHi != "32" || !got.Bullish[0].FormedAt.Equal(structStart.Add(7*time.Hour)) {
		t.Errorf("oldest kept = %+v", got.Bullish[0])
	}
	if got.Bullish[4].ZoneLo != "37" || got.Bullish[4].ZoneHi != "40" || !got.Bullish[4].FormedAt.Equal(structStart.Add(11*time.Hour)) {
		t.Errorf("newest kept = %+v", got.Bullish[4])
	}
}
