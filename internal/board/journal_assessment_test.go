package board

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

type memAssessments struct {
	journal  *memJournal
	rows     []predictions.TradeJournalAssessment
	err      error
	entryErr error
}

func (m *memAssessments) ReadTradeJournalDetail(ctx context.Context, owner string, id int64) (predictions.TradeJournalDetail, error) {
	if m.entryErr != nil {
		return predictions.TradeJournalDetail{}, m.entryErr
	}
	entry, err := m.journal.GetTradeJournalEntry(ctx, owner, id)
	if err != nil {
		return predictions.TradeJournalDetail{}, err
	}
	out := predictions.TradeJournalDetail{Entry: entry, AssessmentError: m.err}
	for _, a := range m.rows {
		if journalOwnerMatch(a.OwnerEmail, owner) && a.EntryID == id {
			out.Assessment = &a
		}
	}
	return out, nil
}

func TestJournalDetailShowsTheLatestAssessment(t *testing.T) {
	entry := handlerJournalEntry(1, "SYNTH")
	entry.Lesson = "operator lesson"
	mem := newMemJournal(entry)
	reader := &memAssessments{journal: mem}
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

func TestJournalDetailReadsSnapshotForGetAndRefusedSave(t *testing.T) {
	old := handlerJournalEntry(1, "SYNTH")
	old.Version, old.Lesson = 2, "snapshot lesson"
	live := old
	live.Version, live.Lesson = 3, "later lesson"
	reader := &memAssessments{journal: newMemJournal(old), rows: []predictions.TradeJournalAssessment{{
		EntryID: 1, EntryVersion: 2, OwnerEmail: old.OwnerEmail, Findings: "snapshot assessment",
	}}}
	raw, err := New(&fixture{}, WithTradeJournal(newMemJournal(live)), WithTradeJournalAssessments(reader))
	if err != nil {
		t.Fatal(err)
	}
	h := withOperator(raw, old.OwnerEmail)
	form := validJournalPostForm()
	form.Set("base_version", "2")
	form.Set("setup_tags", "order_block")

	body := request(t, h, http.MethodGet, "/journal/1", false, http.StatusOK)
	requireText(t, body, "snapshot lesson", "snapshot assessment")
	rejectText(t, body, "later lesson", "이전 버전(버전")

	// The live store rejects the stale version. The rendered pair stays together.
	rec := journalPost(t, h, "/journal/1", form, "http://example.com")
	if rec.Code != http.StatusConflict {
		t.Fatalf("refused save = %d", rec.Code)
	}
	requireText(t, rec.Body.String(), "snapshot lesson", "snapshot assessment")
	rejectText(t, rec.Body.String(), "later lesson", "이전 버전(버전")

	request(t, h, http.MethodGet, "/journal/2", false, http.StatusNotFound)
	reader.entryErr = errors.New("entry read failed")
	body = request(t, h, http.MethodGet, "/journal/1", false, http.StatusServiceUnavailable)
	requireText(t, body, "거래 일지를 불러오지 못했습니다.")
	rejectText(t, body, "snapshot assessment", "entry read failed")
}
