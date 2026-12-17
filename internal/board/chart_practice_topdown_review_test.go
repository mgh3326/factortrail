package board

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/mgh3326/factortrail/internal/providers/binancepublic"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

type topDownReviewMemory struct {
	*topDownMemory
	reviews map[int64]predictions.TopDownReview
	err     error
}

func (m topDownReviewMemory) LatestTopDownReviews(_ context.Context, ids []int64) (map[int64]predictions.TopDownReview, error) {
	out := map[int64]predictions.TopDownReview{}
	for _, id := range ids {
		if r, ok := m.reviews[id]; ok {
			out[id] = r
		}
	}
	return out, m.err
}

func TestTopDownJournalShowsTheReviewLine(t *testing.T) {
	_, mem, _ := topDownTestHandler(t)
	row := tdTestRow()
	row.TriggerAt, row.HTFTrend, row.OwnerEmail, row.Note = topDownTriggerBar().At, "range", "op@example.com", "plan-note"
	if err := mem.InsertTopDownPractice(context.Background(), row); err != nil {
		t.Fatal(err)
	}
	reviews := topDownReviewMemory{topDownMemory: mem, reviews: map[int64]predictions.TopDownReview{
		mem.plans[0].ID: {StopReason: "entered_early", Lesson: "<b>마감 확인</b>", ReentryEvidence: []string{"sweep", "level"}},
	}}
	journal := topDownURL("binance", "BTCUSDT", "1h", "journal")
	empty := binancepublic.NewWithTransport(roundTrip(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("[]"))}, nil
	}))
	render := func(store PracticeStore) string {
		t.Helper()
		h, err := New(&fixture{}, WithBinance(&fakeBinance{klines: empty}), WithChartPractice(store))
		if err != nil {
			t.Fatal(err)
		}
		return request(t, withOperator(h, "op@example.com"), http.MethodGet, journal, false, http.StatusOK)
	}

	page := render(reviews)
	requireText(t, page, "plan-note", "손절 검토 · 이른 진입 · &lt;b&gt;마감 확인&lt;/b&gt; · 재진입 근거 유동성 스윕 · 가격 수준")

	reviews.err = errors.New("down")
	page = render(reviews)
	requireText(t, page, "plan-note", "손절 검토를 불러오지 못했습니다.")

	// A store without reviews keeps the journal as it was.
	rejectText(t, render(mem), "손절 검토")
}
