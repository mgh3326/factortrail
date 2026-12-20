package topdown

import (
	"context"
	"slices"
	"testing"
	"time"
)

func TestChartTimeframesByMarket(t *testing.T) {
	for _, market := range []string{"upbit", "binance"} {
		if got := Step(market, "12h"); got != 12*time.Hour {
			t.Errorf("%s 12h step = %s", market, got)
		}
	}
	for _, market := range []string{"kr", "us"} {
		if got := Step(market, "12h"); got != 0 {
			t.Errorf("%s 12h step = %s, want none", market, got)
		}
		if got := Step(market, "4h"); got != 4*time.Hour {
			t.Errorf("%s 4h step = %s", market, got)
		}
	}
	// A top-down plan is scored from Binance klines, so only Binance has the
	// three timeframes one needs.
	for market, want := range map[string][]string{
		"binance": {"1d", "12h", "4h", "1h"}, "upbit": {"1d", "1h"}, "kr": {"1d", "1h"},
	} {
		all, highs := Intervals(market)
		if !slices.Equal(all, want) || !slices.Equal(highs, []string{"1d"}) {
			t.Errorf("%s intervals = %v %v", market, all, highs)
		}
	}
	if MarketDays("binance", "4h") != 14 || MarketDays("upbit", "4h") != 40 || MarketDays("upbit", "12h") != 40 {
		t.Error("window days changed")
	}
}

func TestBinanceCountRejectsUnknownTimeframe(t *testing.T) {
	if count := BinanceCount("5m", 14); count != 0 {
		t.Fatalf("unknown timeframe count = %d", count)
	}
	if _, err := Window(context.Background(), nil, "BTCUSDT", "5m", time.Now()); err == nil {
		t.Fatal("window accepted an unknown timeframe")
	}
}
