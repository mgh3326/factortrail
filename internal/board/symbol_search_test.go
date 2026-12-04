package board

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	at "github.com/mgh3326/factortrail/internal/providers/autotrader"
)

func TestSymbolSearchListsAmbiguousNamesAndRoutesUniqueName(t *testing.T) {
	run := testRun("kr")
	run.Boards["buy"] = []at.ScoringRow{{Symbol: "SYN001", Name: "중복기업"}}
	run.Boards["sell"] = []at.ScoringRow{{Symbol: "SYN002", Name: "중복기업"}, {Symbol: "010120", Name: "LS ELECTRIC"}}
	f := &fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}}
	h := handlerFor(t, f)
	page := request(t, h, "GET", "/symbol/search?market=kr&q=%EC%A4%91%EB%B3%B5%EA%B8%B0%EC%97%85", false, http.StatusOK)
	requireText(t, page, "SYN001", "SYN002", "중복기업")
	unique := httptest.NewRecorder()
	h.ServeHTTP(unique, httptest.NewRequest("GET", "/symbol/search?market=kr&q=LS%20ELECTRIC", nil))
	if unique.Code != http.StatusSeeOther || !strings.Contains(unique.Header().Get("Location"), "symbol=010120") {
		t.Fatalf("unique name response = %d, location %q", unique.Code, unique.Header().Get("Location"))
	}
	code := httptest.NewRecorder()
	h.ServeHTTP(code, httptest.NewRequest("GET", "/symbol/search?market=kr&q=010120", nil))
	if code.Code != http.StatusSeeOther || !strings.Contains(code.Header().Get("Location"), "symbol=010120") {
		t.Fatalf("code response = %d, location %q", code.Code, code.Header().Get("Location"))
	}
	for _, name := range []string{"LS%20ELECTRIC", "LS%EC%9D%BC%EB%A0%89%ED%8A%B8%EB%A6%AD", "ELECTRIC", "LS"} {
		response := httptest.NewRecorder()
		h.ServeHTTP(response, httptest.NewRequest("GET", "/symbol/search?market=kr&q="+name, nil))
		if response.Code != http.StatusSeeOther || !strings.Contains(response.Header().Get("Location"), "symbol=010120") {
			t.Errorf("name search %q response = %d, location %q", name, response.Code, response.Header().Get("Location"))
		}
	}
}

func TestSymbolSearchNameWinsOverUnknownASCIIAndVerifiedCodeWinsOverName(t *testing.T) {
	run := testRun("us")
	run.Boards["buy"] = []at.ScoringRow{{Symbol: "TSLA", Name: "Tesla"}, {Symbol: "MSFT", Name: "Microsoft"}}
	h := handlerFor(t, &fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}})
	for query, want := range map[string]string{"Tesla": "TSLA", "TSLA": "TSLA"} {
		response := httptest.NewRecorder()
		h.ServeHTTP(response, httptest.NewRequest("GET", "/symbol/search?market=us&q="+url.QueryEscape(query), nil))
		if response.Code != http.StatusSeeOther || !strings.Contains(response.Header().Get("Location"), "symbol="+want) {
			t.Errorf("search %q response = %d, location %q", query, response.Code, response.Header().Get("Location"))
		}
	}
}

func TestSymbolSearchExactCodeWinsOverAnotherName(t *testing.T) {
	run := testRun("kr")
	run.Boards["buy"] = []at.ScoringRow{{Symbol: "010120", Name: "LS ELECTRIC"}}
	run.Boards["sell"] = []at.ScoringRow{{Symbol: "005930", Name: "010120 Holdings"}}
	h := handlerFor(t, &fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}})
	response := httptest.NewRecorder()
	h.ServeHTTP(response, httptest.NewRequest("GET", "/symbol/search?market=kr&q=010120", nil))
	if response.Code != http.StatusSeeOther || !strings.Contains(response.Header().Get("Location"), "symbol=010120") {
		t.Fatalf("exact code response = %d, location %q", response.Code, response.Header().Get("Location"))
	}
}
