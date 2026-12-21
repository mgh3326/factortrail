package mcp

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
	"github.com/mgh3326/factortrail/internal/providers/autotrader/fake"
)

type barsFunc func(context.Context, *autotrader.GetBarsParams) (autotrader.Result, error)

func (f barsFunc) GetBars(ctx context.Context, q *autotrader.GetBarsParams) (autotrader.Result, error) {
	return f(ctx, q)
}

func testProvider(t *testing.T) *autotrader.Provider {
	t.Helper()
	up := fake.NewServer(t, testToken)
	tokenPath := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenPath, []byte(testToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	prov, err := autotrader.New(autotrader.Config{BaseURL: up.URL, TokenFile: tokenPath})
	if err != nil {
		t.Fatal(err)
	}
	return prov
}

func TestGetBarsOptionOverridesOnlyGetBars(t *testing.T) {
	calls := 0
	bars := barsFunc(func(_ context.Context, q *autotrader.GetBarsParams) (autotrader.Result, error) {
		calls++
		if q.Symbol != "KRW-BTC" || string(q.Tf) != "1d" {
			t.Errorf("params = %+v", q)
		}
		return autotrader.Result{"served_by": "direct"}, nil
	})
	s := predServer(t, Options{Retro: testProvider(t), GetBars: bars})
	out := s.call(t, "get_bars", map[string]any{
		"symbol": "KRW-BTC", "market": "crypto", "tf": "1d", "from": "2026-01-02", "to": "2026-01-02",
	})
	if out.IsError || calls != 1 {
		t.Fatalf("get_bars isError=%v calls=%d content=%s", out.IsError, calls, out.text())
	}
	var got map[string]any
	if err := json.Unmarshal(out.StructuredContent, &got); err != nil || got["served_by"] != "direct" {
		t.Fatalf("get_bars content = %s, err=%v", out.StructuredContent, err)
	}
	// Another retro operation still goes to the AT upstream.
	day := s.call(t, "retro_day", map[string]any{"market": "XSYN", "date": "2026-01-02"})
	if day.IsError || len(day.StructuredContent) == 0 {
		t.Fatalf("retro_day isError=%v content=%s", day.IsError, day.text())
	}
}

func TestGetBarsOptionServesWithoutRetroUpstream(t *testing.T) {
	calls := 0
	bars := barsFunc(func(_ context.Context, _ *autotrader.GetBarsParams) (autotrader.Result, error) {
		calls++
		return autotrader.Result{"served_by": "direct", "data": []any{}}, nil
	})
	s := predServer(t, Options{GetBars: bars})
	out := s.call(t, "get_bars", map[string]any{
		"symbol": "KRW-BTC", "market": "crypto", "tf": "1d", "from": "2026-01-02", "to": "2026-01-02",
	})
	if out.IsError || calls != 1 {
		t.Fatalf("get_bars isError=%v calls=%d content=%s", out.IsError, calls, out.text())
	}
	names := toolNamesOf(t, s)
	found := false
	for _, name := range names {
		if name == "retro_symbol_minutes" {
			found = true
		}
	}
	if !found {
		t.Fatalf("retro_symbol_minutes missing with GetBars configured: %v", names)
	}
	minutes := s.call(t, "retro_symbol_minutes", map[string]any{
		"market": "kr", "symbol": "005930", "from": "2026-01-02", "to": "2026-01-02",
		"cutoff": "2026-01-03T00:00:00Z",
	})
	if minutes.IsError || calls != 2 {
		t.Fatalf("retro_symbol_minutes isError=%v calls=%d content=%s", minutes.IsError, calls, minutes.text())
	}
	other := s.call(t, "retro_day", map[string]any{"market": "XSYN", "date": "2026-01-02"})
	if !other.IsError {
		t.Fatalf("retro_day without an upstream succeeded: %s", other.text())
	}
}
