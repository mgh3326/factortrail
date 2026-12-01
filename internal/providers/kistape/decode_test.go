package kistape

import (
	"bufio"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

// mirrorLines reads the real mirror sample lines captured on 2026-12-01.
func mirrorLines(t *testing.T) []string {
	t.Helper()
	file, err := os.Open("testdata/mirror.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	var lines []string
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	for scanner.Scan() {
		if line := strings.TrimSpace(scanner.Text()); line != "" {
			lines = append(lines, line)
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	if len(lines) != 9 {
		t.Fatalf("fixture has %d lines, want 9", len(lines))
	}
	return lines
}

func decodeOne(t *testing.T, line string) []Quote {
	t.Helper()
	quotes, err := Decode([]byte(line))
	if err != nil {
		t.Fatal(err)
	}
	return quotes
}

func TestDecodeKRXBook(t *testing.T) {
	lines := mirrorLines(t)
	quotes := decodeOne(t, lines[0])
	if len(quotes) != 1 {
		t.Fatalf("quotes = %d, want 1", len(quotes))
	}
	quote := quotes[0]
	if quote.Kind != KindBook || quote.Symbol != "005930" || quote.Venue != VenueKRX ||
		quote.Market != "kr" || quote.Session != "mock" || quote.SessionLabel != "모의" ||
		quote.Source != Source {
		t.Fatalf("quote identity = %+v", quote)
	}
	if quote.ProviderTime.Raw != "085959" {
		t.Errorf("provider raw = %q", quote.ProviderTime.Raw)
	}
	wantTime := time.Date(2026, 12, 1, 8, 59, 59, 0, kst)
	if !quote.ProviderTime.Time.Equal(wantTime) {
		t.Errorf("provider time = %v, want %v", quote.ProviderTime.Time, wantTime)
	}
	if !quote.FirstReceivedAt.Equal(time.Date(2026, 12, 1, 0, 0, 0, 175443188, time.UTC)) {
		t.Errorf("first received = %v", quote.FirstReceivedAt)
	}
	if quote.BestAsk == nil || *quote.BestAsk != (Level{Price: 195000, Qty: 1184}) {
		t.Errorf("best ask = %+v", quote.BestAsk)
	}
	if quote.BestBid == nil || *quote.BestBid != (Level{Price: 194900, Qty: 17}) {
		t.Errorf("best bid = %+v", quote.BestBid)
	}
	if quote.Price != 195000 || quote.Change != 3300 || quote.ChangeSign != "2" || quote.ChangePercent != "1.72" {
		t.Errorf("price/change = %d/%d/%s/%s", quote.Price, quote.Change, quote.ChangeSign, quote.ChangePercent)
	}

	second := decodeOne(t, lines[1])[0]
	if second.Symbol != "105560" || second.BestAsk == nil || *second.BestAsk != (Level{Price: 149700, Qty: 849}) ||
		second.BestBid == nil || *second.BestBid != (Level{Price: 148500, Qty: 370}) {
		t.Errorf("second book = %+v", second)
	}
	if second.Price != 149700 || second.Change != 4300 || second.ChangePercent != "2.96" {
		t.Errorf("second price/change = %d/%d/%s", second.Price, second.Change, second.ChangePercent)
	}
}

func TestDecodeNXTBookWith62LiveFields(t *testing.T) {
	lines := mirrorLines(t)
	quotes := decodeOne(t, lines[2])
	if len(quotes) != 1 {
		t.Fatalf("quotes = %d, want 1", len(quotes))
	}
	quote := quotes[0]
	if quote.Kind != KindBook || quote.Symbol != "005930" || quote.Venue != VenueNXT {
		t.Fatalf("quote = %+v", quote)
	}
	if quote.ProviderTime.Raw != "154000" {
		t.Errorf("provider raw = %q", quote.ProviderTime.Raw)
	}
	if quote.BestAsk == nil || *quote.BestAsk != (Level{Price: 193000, Qty: 11618}) {
		t.Errorf("best ask = %+v", quote.BestAsk)
	}
	if quote.BestBid == nil || *quote.BestBid != (Level{Price: 192900, Qty: 1536}) {
		t.Errorf("best bid = %+v", quote.BestBid)
	}
	// The 62-field live layout's trailing fields are not verified, so the
	// decoder never invents a price from them.
	if quote.Price != 0 || quote.Change != 0 || quote.ChangePercent != "" {
		t.Errorf("unverified trailing price read as %d/%d/%s", quote.Price, quote.Change, quote.ChangePercent)
	}

	other := decodeOne(t, lines[3])[0]
	if other.Symbol != "005380" || other.BestAsk == nil || *other.BestAsk != (Level{Price: 279500, Qty: 371}) ||
		other.BestBid == nil || *other.BestBid != (Level{Price: 279000, Qty: 727}) {
		t.Errorf("second NXT book = %+v", other)
	}
}

func TestDecodeMultiRecordTrade(t *testing.T) {
	lines := mirrorLines(t)
	quotes := decodeOne(t, lines[7])
	if len(quotes) != 2 {
		t.Fatalf("quotes = %d, want 2", len(quotes))
	}
	for i, wantVolume := range []int64{40, 30} {
		quote := quotes[i]
		if quote.Kind != KindTrade || quote.Symbol != "000660" || quote.Venue != VenueKRX {
			t.Fatalf("quote %d = %+v", i, quote)
		}
		if quote.Price != 1274000 || quote.TradePrice != 1274000 || quote.TradeVolume != wantVolume {
			t.Errorf("quote %d price/volume = %d/%d", i, quote.Price, quote.TradeVolume)
		}
		if quote.Change != 37000 || quote.ChangeSign != "2" || quote.ChangePercent != "2.99" {
			t.Errorf("quote %d change = %d/%s/%s", i, quote.Change, quote.ChangeSign, quote.ChangePercent)
		}
		if quote.ProviderTime.Raw != "090005" {
			t.Errorf("quote %d provider raw = %q", i, quote.ProviderTime.Raw)
		}
	}
}

func TestDecodeResyncMarksStale(t *testing.T) {
	lines := mirrorLines(t)
	for _, test := range []struct {
		index  int
		symbol string
		venue  string
	}{
		{4, "000660", VenueKRX},
		{5, "035420", VenueKRX},
		{8, "105560", VenueNXT},
	} {
		t.Run(test.symbol+"-"+test.venue, func(t *testing.T) {
			quote := decodeOne(t, lines[test.index])[0]
			if quote.Kind != KindResync || quote.Symbol != test.symbol || quote.Venue != test.venue {
				t.Fatalf("resync quote = %+v", quote)
			}
			if !quote.Stale || quote.Freshness != FreshnessStale {
				t.Errorf("resync freshness = %q stale=%v", quote.Freshness, quote.Stale)
			}
			if quote.SessionLabel != "모의" {
				t.Errorf("resync session label = %q", quote.SessionLabel)
			}
		})
	}
}

func TestDecodeFrameErrorSkipsUnparseableFrame(t *testing.T) {
	lines := mirrorLines(t)
	if _, err := Decode([]byte(lines[6])); err == nil {
		t.Fatal("malformed frame_error decoded")
	}
}

func TestDecodeFrameErrorUsesFullyParsedRaw(t *testing.T) {
	lines := mirrorLines(t)
	var trade lineRecord
	if err := json.Unmarshal([]byte(lines[7]), &trade); err != nil {
		t.Fatal(err)
	}
	trade.Kind = "frame_error"
	trade.Venue = ""
	line, err := json.Marshal(trade)
	if err != nil {
		t.Fatal(err)
	}
	quotes, err := Decode(line)
	if err != nil {
		t.Fatal(err)
	}
	if len(quotes) != 2 || quotes[0].Kind != KindTrade || quotes[0].Venue != VenueKRX {
		t.Fatalf("frame_error quotes = %+v", quotes)
	}
}

func TestSessionLabels(t *testing.T) {
	for session, want := range map[string]string{
		"live": "실전", "mock": "모의", "": LabelUnknown, "unknown": LabelUnknown,
	} {
		if got := SessionLabel(session); got != want {
			t.Errorf("SessionLabel(%q) = %q, want %q", session, got, want)
		}
		if want == LabelUnknown && ExpectedFrames(session) {
			t.Errorf("unknown session %q expects frames", session)
		}
	}
}
