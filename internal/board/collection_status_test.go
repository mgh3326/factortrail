package board

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/collectionusage"
	at "github.com/mgh3326/factortrail/internal/providers/autotrader"
)

type collectionStatusFixture struct{ value at.CollectionStatus }

func (f collectionStatusFixture) Read(context.Context) (at.CollectionStatus, error) {
	return f.value, nil
}

func TestCollectionStatusTabRendersFixtureStatesAndLocalHits(t *testing.T) {
	zero, four, nine, eight, ten, five, tenSeconds := 0, 4, 9, 8, 10, 5000, 10000
	last := time.Date(2026, 12, 4, 1, 0, 0, 0, time.UTC)
	status := at.CollectionStatus{AsOf: last, Collectors: []at.CollectionStatusCollector{
		{
			Job: "fresh.yaml", Verdict: "KEEP",
			Consumers: []at.CollectionStatusConsumer{{Kind: "board"}, {Kind: "mcp"}, {Kind: "strategy"}, {Kind: "trigger"}, {Kind: "retro"}, {Kind: "backtest"}},
			Tables:    []at.CollectionStatusTable{{Name: "research.kr_candles_1m", Freshness: "fresh", LatestAt: &last, Rows1D: &four, Rows7D: &nine}},
			LastUse:   map[string]at.CollectionConsumerUse{"board": {State: "unverified"}, "mcp": {State: "unverified"}},
			OnDemand:  &at.CollectionOnDemand{Count: &ten, Filled: &eight, Failed: &zero, P50LatencyMS: &five, P95LatencyMS: &tenSeconds},
			RunCount:  nil,
		},
		{Job: "late.yaml", Verdict: "ON-DEMAND", Consumers: []at.CollectionStatusConsumer{{Kind: "mcp"}}, Tables: []at.CollectionStatusTable{{Name: "research.us_candles_1m", Freshness: "late"}}},
		{Job: "missing.yaml", Verdict: "RETIRE-candidate", Consumers: []at.CollectionStatusConsumer{{Kind: "board"}}, Tables: []at.CollectionStatusTable{{Name: "research.kr_rsi_5m", Freshness: "missing"}}},
	}}
	usage := collectionusage.New()
	usage.Record("board", "research.kr_candles_1m", last)
	usage.Record("board", "research.kr_candles_1m", last.Add(time.Second))
	h, err := New(&fixture{run: testRun("kr")}, WithCollectionStatus(collectionStatusFixture{status}, usage))
	if err != nil {
		t.Fatal(err)
	}
	body := request(t, h, http.MethodGet, "/collection-status", false, http.StatusOK)
	for _, want := range []string{"fresh.yaml", "유지", "요청 시 조회", "중단 후보", "보드", "MCP", "최신", "지연", "누락", "미확인", "스케줄러 미관측", "80%", "5000 ms", "10000 ms", "2회", last.Add(time.Second).Local().Format("2006-01-02 15:04:05 MST")} {
		if !strings.Contains(body, want) {
			t.Errorf("status page missing %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "사용 없음") {
		t.Fatal("unverified use was rendered as no use")
	}
}
