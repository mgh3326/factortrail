package autotrader

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCollectionStatusReaderUsesTokenAndDecodesFixture(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != collectionStatusPath {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		if got := r.Header.Get(collectionStatusTokenHeader); got != "fixture-token" {
			t.Errorf("token header = %q", got)
		}
		fmt.Fprint(w, `{"as_of":"2026-12-04T01:00:00Z","collectors":[{"job":"fixture.yaml","verdict":"KEEP","consumers":[{"kind":"board","evidence_path":"internal/board/board.go"}],"tables":[{"name":"research.kr_candles_1m","timestamp":"retrieved_at","scope":"table","freshness":"fresh","reason":null,"latest_at":"2026-12-04T00:59:00Z","rows_1d":4,"rows_7d":9}],"last_use":{"board":{"state":"unverified","last_used_at":null,"reason":"marker_missing"}},"on_demand":{"window":"utc_day","date":"2026-12-04","count":10,"filled":8,"failed":1,"p50_latency_ms":5000,"p95_latency_ms":10000,"reason":null},"run_count":null,"run_count_reason":"scheduler_not_observed"}]}`)
	}))
	defer server.Close()

	reader, err := NewCollectionStatusReader(server.URL, "fixture-token")
	if err != nil {
		t.Fatal(err)
	}
	got, err := reader.Read(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Collectors) != 1 || got.Collectors[0].Job != "fixture.yaml" {
		t.Fatalf("collectors = %+v", got.Collectors)
	}
	c := got.Collectors[0]
	if c.Tables[0].Freshness != "fresh" || c.Tables[0].Rows1D == nil || *c.Tables[0].Rows1D != 4 {
		t.Fatalf("table = %+v", c.Tables[0])
	}
	if c.RunCount != nil || c.LastUse["board"].State != "unverified" || c.OnDemand.P95LatencyMS == nil {
		t.Fatalf("optional status fields were lost: %+v", c)
	}
}
