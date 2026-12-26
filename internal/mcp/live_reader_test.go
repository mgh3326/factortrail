package mcp

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/mgh3326/factortrail/internal/auth"
	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

func TestMCPReaderSeesAndCallsOnlyTheThirteenReadTools(t *testing.T) {
	want := []string{
		"data_gaps", "get_bars", "holdings", "latest_symbol", "retro_day", "retro_decisions", "retro_funnel",
		"retro_positions", "retro_scoreboard", "retro_symbol", "retro_symbol_minutes", "retro_timeline", "retro_trades",
	}
	latest, err := autotrader.NewMinuteRequests("https://at.example", "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	h, err := NewHandler(Options{
		Profile: "retro", Retro: &fakeRetro{}, Latest: latest, Predictions: &memStore{}, TradePlans: &memPlans{},
		Positions: &memPositions{}, Lines: &memLines{}, Quiz: &comparisonQuizFixture{}, TopDown: &memTopDown{},
		Journal: &memJournalStore{}, OperatorEmails: []string{"operator@example.com"},
	})
	if err != nil {
		t.Fatal(err)
	}
	as := func(id auth.Identity) *retroServer {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h.ServeHTTP(w, r.WithContext(auth.WithIdentity(r.Context(), id)))
		}))
		t.Cleanup(srv.Close)
		return &retroServer{mcp: srv, logs: &bytes.Buffer{}}
	}
	reader, operator := as(auth.Identity{MCPReader: "synthetic.access"}), as(auth.Identity{Email: "operator@example.com"})
	if got := toolNamesOf(t, reader); !slices.Equal(got, want) {
		t.Fatalf("reader tools = %v", got)
	}
	refused := 0
	for _, name := range toolNamesOf(t, operator) {
		if slices.Contains(want, name) {
			continue
		}
		refused++
		if _, rpcErr := reader.rpc(t, "tools/call", map[string]any{"name": name, "arguments": map[string]any{}}); rpcErr == nil {
			t.Errorf("reader reached %s", name)
		}
	}
	if refused < 20 {
		t.Fatalf("only %d other tools were tried; the fixture no longer lists the write tools", refused)
	}
	if tr := reader.call(t, "holdings", map[string]any{}); !tr.IsError || tr.text() != "보유 종목 조회가 설정되지 않았습니다." {
		t.Errorf("holdings did not reach its handler: %s", tr.text())
	}
}
