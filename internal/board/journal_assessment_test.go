package board

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

type memAssessments struct {
	rows []predictions.TradeJournalAssessment
	err  error
}

func (m *memAssessments) LatestTradeJournalAssessments(_ context.Context, owner string, ids []int64) (map[int64]predictions.TradeJournalAssessment, error) {
	out := map[int64]predictions.TradeJournalAssessment{}
	for _, a := range m.rows {
		if journalOwnerMatch(a.OwnerEmail, owner) && slices.Contains(ids, a.EntryID) {
			out[a.EntryID] = a
		}
	}
	return out, m.err
}

func TestJournalDetailShowsTheLatestAssessment(t *testing.T) {
	entry := handlerJournalEntry(1, "SYNTH")
	entry.Lesson = "operator lesson"
	mem := newMemJournal(entry)
	reader := &memAssessments{}
	raw, err := New(&fixture{}, WithTradeJournal(mem), WithTradeJournalAssessments(reader))
	if err != nil {
		t.Fatal(err)
	}
	h := withOperator(raw, "owner@example.com")

	body := request(t, h, http.MethodGet, "/journal/1", false, http.StatusOK)
	rejectText(t, body, "어시스턴트 평가")

	assessment := predictions.TradeJournalAssessment{
		ID: 1, EntryID: 1, EntryVersion: 1, OwnerEmail: "owner@example.com", Author: "claude",
		TradeJournalGrades: predictions.TradeJournalGrades{PlanBeforeEntry: "met", StopRespected: "not_met",
			RRAtLeast15: "unknown", WithHTFTrend: "met", GroundsCountOK: "met"},
		Findings: "superseded finding", NextAction: "superseded action", CreatedAt: time.Date(2026, 1, 6, 0, 30, 0, 0, time.UTC),
	}
	latest := assessment
	latest.ID, latest.Findings, latest.NextAction = 2, "<b>synthetic finding</b>", "synthetic action"
	reader.rows = []predictions.TradeJournalAssessment{assessment, latest}

	body = request(t, h, http.MethodGet, "/journal/1", false, http.StatusOK)
	requireText(t, body, "어시스턴트 평가", "어시스턴트가 남긴 평가입니다", "작성자 claude", "작성 시각 "+practiceTime(latest.CreatedAt),
		"<dt>진입 전 계획</dt><dd>충족</dd>", "<dt>손절 준수</dt><dd>미충족</dd>", "<dt>손익비 1.5 이상</dt><dd>알 수 없음</dd>",
		"<dt>상위 추세 방향</dt><dd>충족</dd>", "<dt>근거 개수 충족</dt><dd>충족</dd>",
		"&lt;b&gt;synthetic finding&lt;/b&gt;", "synthetic action")
	rejectText(t, body, "superseded", "이전 버전(버전", "<b>synthetic")
	if strings.Index(body, "operator lesson") > strings.Index(body, "어시스턴트 평가") {
		t.Error("the assessment is not under the operator's notes")
	}

	// The entry moved on after the assessment was written.
	moved := mem.entries[1]
	moved.Version = 3
	mem.entries[1] = moved
	body = request(t, h, http.MethodGet, "/journal/1", false, http.StatusOK)
	requireText(t, body, "이 평가는 일지의 이전 버전(버전 1)을 보고 작성했습니다. 지금 일지는 버전 3입니다.")

	// A refused edit re-renders the page with the assessment still on it.
	form := validJournalPostForm()
	form.Set("base_version", "3")
	form.Set("initial_stop", "110")
	rec := journalPost(t, h, "/journal/1", form, "http://example.com")
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "synthetic action") {
		t.Fatalf("edit error = %d", rec.Code)
	}

	reader.err = errors.New("no grant")
	body = request(t, h, http.MethodGet, "/journal/1", false, http.StatusOK)
	requireText(t, body, "어시스턴트 평가를 불러오지 못했습니다.", "operator lesson")
	rejectText(t, body, "synthetic action", "no grant")
}
