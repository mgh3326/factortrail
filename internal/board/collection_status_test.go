package board

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/collectionusage"
	at "github.com/mgh3326/factortrail/internal/providers/autotrader"
)

func TestCollectionStatusTabRendersDecodedHTTPFixtureStatesAndLocalHits(t *testing.T) {
	fixtureJSON := `{"as_of":"2026-12-04T01:00:00Z","collectors":[
	{"job":"fresh.yaml","verdict":"KEEP","consumers":[{"kind":"board"},{"kind":"mcp"}],"tables":[{"name":"research.kr_candles_1m","freshness":"fresh","latest_at":"2026-12-04T01:00:00Z","rows_1d":4,"rows_7d":9}],"last_use":{"board":{"state":"unverified"},"mcp":{"state":"unverified"}},"on_demand":{"count":10,"filled":8,"failed":0,"p50_latency_ms":5000,"p95_latency_ms":10000},"run_count":null},
	{"job":"late.yaml","verdict":"ON-DEMAND","consumers":[{"kind":"mcp"}],"tables":[{"name":"research.us_candles_1m","freshness":"late"}]},
	{"job":"missing.yaml","verdict":"RETIRE-candidate","consumers":[{"kind":"board"}],"tables":[{"name":"research.kr_rsi_5m","freshness":"missing"}]}]}`
	atServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, fixtureJSON) }))
	defer atServer.Close()
	reader, err := at.NewCollectionStatusReader(atServer.URL, "synthetic-token")
	if err != nil {
		t.Fatal(err)
	}
	usage := collectionusage.New()
	last, _ := time.Parse(time.RFC3339, "2026-12-04T01:00:01Z")
	usage.Record("board", "research.kr_candles_1m", last)
	h, err := New(&fixture{run: testRun("kr")}, WithCollectionStatus(reader, usage))
	if err != nil {
		t.Fatal(err)
	}
	body := request(t, h, http.MethodGet, "/collection-status", false, http.StatusOK)
	for _, want := range []string{"fresh.yaml", "유지", "요청 시 조회", "중단 후보", "최신", "지연", "누락", "스케줄러 미관측", "80%", "5000 ms", "10000 ms", "1회"} {
		if !strings.Contains(body, want) {
			t.Errorf("status page missing %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "사용 없음") {
		t.Fatal("unverified use was rendered as no use")
	}
	freshStart := strings.Index(body, `data-collector="fresh.yaml"`)
	lateStart := strings.Index(body, `data-collector="late.yaml"`)
	missingStart := strings.Index(body, `data-collector="missing.yaml"`)
	if freshStart < 0 || lateStart < 0 || missingStart < 0 {
		t.Fatalf("missing collector sections:\n%s", body)
	}
	fresh, late, missing := body[freshStart:lateStart], body[lateStart:missingStart], body[missingStart:]
	if !strings.Contains(fresh, `<li data-consumer="MCP">MCP · 미확인</li>`) || !strings.Contains(fresh, `<th scope="row">research.kr_candles_1m</th><td>최신</td>`) {
		t.Fatalf("fresh row or unverified MCP consumer was not rendered in its row:\n%s", fresh)
	}
	if !strings.Contains(late, `<th scope="row">research.us_candles_1m</th><td>지연</td>`) || !strings.Contains(missing, `<th scope="row">research.kr_rsi_5m</th><td>누락</td>`) {
		t.Fatalf("late or missing row was not rendered in its own section:\nlate=%s\nmissing=%s", late, missing)
	}
}

func TestUnmatchedBoardPathsDoNotCreateUsageKeys(t *testing.T) {
	usage := collectionusage.New()
	h, err := New(&fixture{run: testRun("kr")}, WithCollectionStatus(nil, usage))
	if err != nil {
		t.Fatal(err)
	}
	request(t, h, http.MethodGet, "/unbounded/path/123", false, http.StatusNotFound)
	if hits := usage.Snapshot(); len(hits) != 0 {
		t.Fatalf("unmatched request created usage keys: %+v", hits)
	}
}
