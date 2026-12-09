package board

import (
	"errors"
	"fmt"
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
// stored run, or "" when it is current.
func latestStaleReason(c cachedRun, now time.Time) string {
	switch {
	case c.lastErr != nil:
		return fmt.Sprintf("새 회차 조회 실패 · %s · 실패 시각 %s", upstreamReason(c.lastErr), date(c.errAt))
	case !c.fetched.IsZero() && now.Sub(c.fetched) > latestStaleAfter:
		return fmt.Sprintf("마지막 정상 수신 후 %d분이 지났습니다", int(now.Sub(c.fetched).Minutes()))
	}
	return ""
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
