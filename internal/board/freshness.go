package board

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

// freshnessView is the three separate times a board surface shows (hk 8603):
// when the run was generated, which input it was computed from, and when the
// board last received data from AT. A "screen refresh" is none of them. Reason
// is empty for a current value; otherwise it says why the value is stale.
type freshnessView struct {
	Generated string
	Basis     string
	// BasisNote says when the input basis is older than the run's own day.
	BasisNote string
	Receipt   string
	Reason    string
}

// buildFreshness reads the run's stored time, the run's price basis and the
// board's last good receipt. receipt is zero when the board has none.
func buildFreshness(run autotrader.ScoringRun, receipt time.Time, reason string) freshnessView {
	v := freshnessView{Generated: date(run.StoredAt), Basis: priceBasisValue(&run), Receipt: "수신 기록 없음", Reason: reason}
	if !receipt.IsZero() {
		v.Receipt = date(receipt)
	}
	if b := run.PriceBasisAt; b != nil && b.In(kst).Format(time.DateOnly) != run.StoredAt.In(kst).Format(time.DateOnly) {
		v.BasisNote = "회차 생성일보다 이전 거래일의 입력입니다"
	}
	return v
}

// latestStaleReason says why the cached default run may not be the newest
// stored run: a different head was observed but is still being loaded, or
// the last read failed. It is empty for a current value.
func latestStaleReason(c cachedRun) string {
	var reason string
	switch {
	case c.lastErr != nil:
		reason = fmt.Sprintf("새 회차 조회 실패 · %s · 실패 시각 %s", upstreamReason(c.lastErr), date(c.errAt))
	case !strings.EqualFold(c.run.ID, c.headID):
		reason = "최신 회차 확인 중"
	default:
		return ""
	}
	if !c.fetched.IsZero() {
		reason += " · 마지막 정상 수신 " + date(c.fetched)
	}
	return reason
}

// atDelayReason names a page that shows a stored answer because AT did not
// answer within the page budget, with the answer's age.
func atDelayReason(fetched time.Time) string {
	if fetched.IsZero() {
		return "AT 응답 지연 · 저장된 값 표시"
	}
	return "AT 응답 지연 · " + ageAt(fetched, time.Now()) + " 기준 값 표시"
}

// upstreamReason names an AT read failure in one short phrase.
func upstreamReason(err error) string {
	var call *autotrader.CallError
	if errors.As(err, &call) {
		switch call.Code {
		case autotrader.ErrorCodeTimeout:
			return "AT 응답 시간 초과"
		case autotrader.ErrorCodeUpstreamUnavailable:
			return "AT 연결 불가"
		case autotrader.ErrorCodeSchemaMismatch:
			return "AT 응답 형식 불일치"
		}
	}
	return "AT 조회 실패"
}
