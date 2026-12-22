package board

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/mgh3326/factortrail/internal/criterionresults"
	"github.com/mgh3326/factortrail/internal/providers/autotrader"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// resultsCriteria is the criteria store with versions and synthetic practice.
type resultsCriteria struct {
	boardCriteriaMemory
	versions []predictions.CriterionVersion
	practice []predictions.TopDownPracticeRow
}

func (m *resultsCriteria) ListCriterionVersions(_ context.Context, key string) ([]predictions.CriterionVersion, error) {
	var out []predictions.CriterionVersion
	for _, v := range m.versions {
		if key == "" || v.Key == key {
			out = append(out, v)
		}
	}
	return out, nil
}

func (m *resultsCriteria) ListOwnedTopDownPractice(context.Context, string) ([]predictions.TopDownPracticeRow, error) {
	return m.practice, nil
}

// oneTripPerV2 holds one mock round trip for version 2 and none for others.
type oneTripPerV2 struct{}

func (oneTripPerV2) MockRoundTrips(_ context.Context, p *autotrader.MockRoundTripsParams) (autotrader.Result, error) {
	data := []any{}
	if *p.StrategyId == "criterion.learn-a.v2" {
		data = append(data, map[string]any{"strategy_id": *p.StrategyId, "mode": "mock", "state": "closed", "currency": "USD", "realized_pnl_amount": "3.00"})
	}
	return autotrader.Result{"data": data, "next_cursor": nil, "truncated": false}, nil
}

func resultsVersion(n int, stop string) predictions.CriterionVersion {
	return predictions.CriterionVersion{CriterionDraft: predictions.CriterionDraft{Key: "learn-a", Concept: "fakeout", StopRule: stop, State: "draft"},
		Version: n, StrategyID: "criterion.learn-a.v" + strconv.Itoa(n)}
}

func newResultsCriteria() *resultsCriteria {
	m := &resultsCriteria{
		versions: []predictions.CriterionVersion{resultsVersion(1, "box_edge"), resultsVersion(2, "beyond_extreme")},
		practice: []predictions.TopDownPracticeRow{{Market: "upbit", Criterion: predictions.CriterionRef{Key: "learn-a", Version: 2}}},
	}
	m.latest = m.versions[1:]
	return m
}

func TestCriterionResultsPage(t *testing.T) {
	entry := handlerJournalEntry(1, "SYNTH")
	entry.Criterion = predictions.CriterionRef{Key: "learn-a", Version: 1}
	journal := newMemJournal(entry)
	entry.OwnerEmail = "owner@example.com"
	criteria := newResultsCriteria()
	criteria.versions = append(criteria.versions, predictions.CriterionVersion{
		CriterionDraft: predictions.CriterionDraft{Key: "new", Concept: "fakeout", StopRule: "box_edge", State: "draft"},
		Version:        1, StrategyID: "criterion.new.v1",
	})
	reader := criterionresults.Reader{Store: struct {
		*resultsCriteria
		*memJournal
	}{criteria, journal}, Mock: oneTripPerV2{}}
	h, err := New(&fixture{}, WithTradeJournal(journal), WithCriteria(criteria), WithCriterionResults(reader))
	if err != nil {
		t.Fatal(err)
	}
	op := withOperator(h, "Owner@example.com")

	requireText(t, request(t, op, http.MethodGet, "/criteria", false, http.StatusOK), `<a href="/criteria/learn-a/results">learn-a</a>`)
	requireText(t, request(t, op, http.MethodGet, "/journal/1", false, http.StatusOK),
		`<a href="/criteria/learn-a/results">learn-a v1</a>`)
	page := request(t, op, http.MethodGet, "/criteria/learn-a/results", false, http.StatusOK)
	requireText(t, page,
		`<form method="get" action="/criteria/learn-a/results" class="chart-pos-form" aria-label="기간">`,
		`<th scope="col">v1</th><th scope="col">v2</th>`,
		`<th scope="row">연습 건수</th><td>0</td><td>1</td>`,
		`<th scope="row">연습 · 결과 알 수 없음</th><td>0</td><td>1</td>`,
		`<th scope="row">연습 평균 R (비용 차감)</th><td>—</td><td>알 수 없음</td>`,
		`<th scope="row">연습 R 알 수 없음</th><td>0</td><td>1</td>`,
		`<th scope="row">일지 건수</th><td>1</td><td>0</td>`,
		`<th scope="row">일지 승률</th><td>100.00%</td><td>—</td>`,
		`<th scope="row">일지 평균 R</th><td>2.00R</td><td>—</td>`,
		`<th scope="row">일지 KRW 손익</th><td>195</td><td>—</td>`,
		`<th scope="row">모의 체결</th><td>실행기 없음 (no runner yet)</td><td>1건</td>`,
		`<th scope="row">모의 USD 손익</th><td>—</td><td>3</td>`,
		// Only the changed rule is listed, side by side.
		`<th scope="row"><code>stop_rule</code></th><td>box_edge</td><td><strong>beyond_extreme (변경)</strong></td>`)
	if strings.Contains(page, `<code>concept</code>`) {
		t.Error("an unchanged field is listed as changed")
	}
	requireText(t, request(t, op, http.MethodGet, "/criteria/learn-a/results?period=month", false, http.StatusOK), `<option value="month" selected>`)

	request(t, h, http.MethodGet, "/criteria/learn-a/results", false, http.StatusUnauthorized)
	request(t, op, http.MethodGet, "/criteria/learn-b/results", false, http.StatusNotFound)
	request(t, op, http.MethodGet, "/criteria/learn-a/results?period=year", false, http.StatusNotFound)
	requireText(t, request(t, op, http.MethodGet, "/criteria/new/results", false, http.StatusOK),
		`<h1>매매 기준 결과 <code>new</code></h1>`, `<form method="get" action="/criteria/new/results"`)
	requireText(t, request(t, op, http.MethodGet, "/criteria/new", false, http.StatusOK), "매매 기준 만들기")

	// The old path sends its readers to the new one and keeps the query string.
	for _, tc := range []struct{ from, to string }{
		{"/criteria/learn-a?period=month", "/criteria/learn-a/results?period=month"},
		{"/criteria/learn-a", "/criteria/learn-a/results"},
	} {
		r := httptest.NewRequest(http.MethodGet, tc.from, nil)
		w := httptest.NewRecorder()
		op.ServeHTTP(w, r)
		if w.Code != http.StatusSeeOther || w.Header().Get("Location") != tc.to {
			t.Errorf("GET %s = %d %q, want 303 %q", tc.from, w.Code, w.Header().Get("Location"), tc.to)
		}
	}

	plain, err := New(&fixture{}, WithCriteria(criteria))
	if err != nil {
		t.Fatal(err)
	}
	plainOp := withOperator(plain, "owner@example.com")
	list := request(t, plainOp, http.MethodGet, "/criteria", false, http.StatusOK)
	if strings.Contains(list, `href="/criteria/learn-a`) {
		t.Error("linked a results page that is not served")
	}
	request(t, plainOp, http.MethodGet, "/criteria/learn-a/results", false, http.StatusNotFound)
	request(t, plainOp, http.MethodGet, "/criteria/learn-a", false, http.StatusNotFound)
}

func TestJournalEntryRecordsACriterionVersion(t *testing.T) {
	mem := newMemJournal()
	mem.addSeedTag("owner@example.com", "my setup", false)
	criteria := newResultsCriteria()
	criteria.versions = criteria.versions[:1]
	h, err := New(&fixture{}, WithTradeJournal(mem), WithCriteria(criteria))
	if err != nil {
		t.Fatal(err)
	}
	op := withOperator(h, "owner@example.com")
	requireText(t, request(t, op, http.MethodGet, "/journal/new", false, http.StatusOK),
		`<select name="criterion">`, `<option value="" selected>기록 안 함</option>`, `<option value="learn-a@1">learn-a v1</option>`)

	form := validJournalPostForm()
	form.Set("criterion", "learn-a@1")
	if got := journalPost(t, op, "/journal/new", form, sameOriginHeader); got.Code != http.StatusSeeOther {
		t.Fatalf("save = %d %s", got.Code, got.Body.String())
	}
	want := predictions.CriterionRef{Key: "learn-a", Version: 1}
	if mem.entries[1].Criterion != want {
		t.Fatalf("stored %+v", mem.entries[1].Criterion)
	}

	// A later version is offered; the saved entry stays on version 1.
	criteria.versions = newResultsCriteria().versions
	requireText(t, request(t, op, http.MethodGet, "/journal/1", false, http.StatusOK),
		`<dt>따른 매매 기준</dt><dd>learn-a v1</dd>`, `<option value="learn-a@1" selected>learn-a v1</option>`, `<option value="learn-a@2">learn-a v2</option>`)

	edit := func(criterion []string) int {
		f := validJournalPostForm()
		f.Set("base_version", strconv.Itoa(mem.entries[1].Version))
		if criterion != nil {
			f["criterion"] = criterion
		}
		return journalPost(t, op, "/journal/1", f, sameOriginHeader).Code
	}
	if code := edit(nil); code != http.StatusSeeOther || mem.entries[1].Criterion != want {
		t.Errorf("edit without the field = %d %+v", code, mem.entries[1].Criterion)
	}
	for _, bad := range []string{"learn-a", "learn-a@0", "learn-a@x"} {
		if code := edit([]string{bad}); code != http.StatusUnprocessableEntity || mem.entries[1].Criterion != want {
			t.Errorf("%q = %d %+v", bad, code, mem.entries[1].Criterion)
		}
	}
	if code := edit([]string{""}); code != http.StatusSeeOther || !mem.entries[1].Criterion.IsZero() {
		t.Errorf("clear = %d %+v", code, mem.entries[1].Criterion)
	}

	// Without a criteria store there is nothing to choose and no field.
	bare := journalHandlerFor(t, newMemJournal())
	if body := request(t, bare, http.MethodGet, "/journal/new", false, http.StatusOK); strings.Contains(body, `name="criterion"`) {
		t.Error("criterion field without a criteria store")
	}
}

func TestPracticePendingItemKeepsTheCriterion(t *testing.T) {
	ref := predictions.CriterionRef{Key: "learn-a", Version: 2}
	row := predictions.TopDownPracticeRow{ID: 7, Market: "upbit", Symbol: "KRW-SYN", Direction: "bull", Criterion: ref}
	if got := practicePendingItem("owner@example.com", row, topDownOutcome{}).Entry.Criterion; got != ref {
		t.Errorf("criterion = %+v", got)
	}
	values := url.Values{"criterion": {criterionChoiceValue(ref)}}
	entry, _, err := journalEntryFromValues(values)
	if err != nil || entry.Criterion != ref {
		t.Errorf("round trip = %+v, %v", entry.Criterion, err)
	}
}
