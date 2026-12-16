package board

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

type boardCriteriaMemory struct {
	drafts []predictions.CriterionDraft
	latest []predictions.CriterionVersion
}

func (m *boardCriteriaMemory) ListCriteria(context.Context) ([]predictions.CriterionVersion, error) {
	return m.latest, nil
}

func (m *boardCriteriaMemory) SaveCriterion(_ context.Context, d predictions.CriterionDraft) (predictions.CriterionVersion, error) {
	if err := d.Validate(); err != nil {
		return predictions.CriterionVersion{}, err
	}
	m.drafts = append(m.drafts, d)
	return predictions.CriterionVersion{CriterionDraft: d, Version: 1}, nil
}

func TestCriteriaPageAndPracticePrefill(t *testing.T) {
	mem := &boardCriteriaMemory{latest: []predictions.CriterionVersion{{
		CriterionDraft: predictions.CriterionDraft{Key: "binance-fakeout", Concept: "fakeout", Markets: []string{"binance"},
			MockAccount: "binance_spot_demo", State: "active"}, Version: 3,
	}}}
	practice := &practiceMemory{rows: []predictions.PracticeRow{{
		OwnerEmail: "op@example.com", Market: "binance", Symbol: "BTCUSDT", TF: "1h", Kind: "fakeout",
	}}}
	h, err := New(nil, WithCriteria(mem), WithChartPractice(practice))
	if err != nil {
		t.Fatal(err)
	}
	op := withOperator(h, "op@example.com")
	page := request(t, op, http.MethodGet, "/criteria", false, http.StatusOK)
	requireText(t, page, "binance-fakeout", "<td>3</td>", "<td>fakeout</td>", "binance", "binance_spot_demo", "active")
	records := request(t, op, http.MethodGet, "/risk-reward-record", false, http.StatusOK)
	path := "/criteria/new?concept=fakeout&market=binance&symbol=BTCUSDT&tf=1h"
	requireText(t, records, strings.ReplaceAll(path, "&", "&amp;"), "이 기록으로 기준 만들기")
	form := request(t, op, http.MethodGet, path, false, http.StatusOK)
	requireText(t, form, "<option selected>fakeout</option>", "<option selected>binance</option>",
		`name="symbols" required value="BTCUSDT"`, `name="tf" required value="1h"`, `method="post" action="/criteria/new"`)
	request(t, h, http.MethodGet, path, false, http.StatusUnauthorized)
	w := postChart(op, "/criteria", url.Values{}, false, sameOriginHeader)
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("write to listing returned %d", w.Code)
	}
}

func TestCriterionFormRequiresOperatorAndSameOrigin(t *testing.T) {
	mem := &boardCriteriaMemory{}
	h, err := New(nil, WithCriteria(mem))
	if err != nil {
		t.Fatal(err)
	}
	values := url.Values{
		"key": {"kr-fakeout"}, "concept": {"fakeout"}, "market": {"kr"}, "symbols": {"005930, 000660"}, "tf": {"1h, 1d"},
		"entry_rule": {"close_back_inside"}, "stop_rule": {"beyond_extreme"}, "target_kind": {"r_multiple"}, "r_multiples": {"1, 2"},
		"risk_kind": {"fraction"}, "risk_value": {"0.01"}, "mock_account": {"kiwoom_mock"}, "state": {"draft"},
		"direction": {"both"}, "max_bars_between": {"12"},
	}
	for _, tc := range []struct {
		name, email, service, origin string
		want                         int
	}{
		{"anonymous", "", "", sameOriginHeader, http.StatusUnauthorized},
		{"service token", "", "automation", sameOriginHeader, http.StatusUnauthorized},
		{"no origin", "op@example.com", "", "", http.StatusForbidden},
		{"cross-origin", "op@example.com", "", "https://outside.example", http.StatusForbidden},
		{"operator same-origin", "op@example.com", "", sameOriginHeader, http.StatusSeeOther},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/criteria/new", strings.NewReader(values.Encode()))
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			r.Header.Set("Origin", tc.origin)
			r.Header.Set("X-Service", tc.service)
			w := httptest.NewRecorder()
			withOperator(h, tc.email).ServeHTTP(w, r)
			if w.Code != tc.want {
				t.Fatalf("POST = %d, want %d: %s", w.Code, tc.want, w.Body.String())
			}
			if tc.want == http.StatusSeeOther && w.Header().Get("Location") != "/criteria" {
				t.Errorf("unexpected redirect %q", w.Header().Get("Location"))
			}
		})
	}
	if len(mem.drafts) != 1 {
		t.Fatalf("saved %d drafts, want 1", len(mem.drafts))
	}
	draft := mem.drafts[0]
	if len(draft.WatchedSymbols["kr"]) != 2 || len(draft.Timeframes) != 2 || draft.Conditions.MaxBarsBetween == nil ||
		*draft.Conditions.MaxBarsBetween != 12 || draft.Risk.Value != 0.01 {
		t.Fatalf("saved form fields = %+v", draft)
	}
	values.Set("mock_account", "alpaca_paper")
	w := postChart(withOperator(h, "op@example.com"), "/criteria/new", values, false, sameOriginHeader)
	if w.Code != http.StatusUnprocessableEntity || len(mem.drafts) != 1 {
		t.Fatalf("mismatched account POST = %d, drafts=%d", w.Code, len(mem.drafts))
	}
	requireText(t, w.Body.String(), "시장에 맞는 모의 계좌를 선택하세요.", `value="kr-fakeout"`)
}
