package board

import (
	"net/http"
	"net/http/httptest"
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
}
