package board

import (
	"net/http"
	"net/url"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

// runNotice serves the small latest-status fragment used on connection. It
// neither fetches nor renders candidate rows.
func (s server) runNotice(w http.ResponseWriter, r *http.Request) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	market := query.Get("market")
	if err != nil || !autotrader.ValidMarket(market) {
		http.NotFound(w, r)
		return
	}
	runs, err := s.source.LatestRun(r.Context(), market)
	if err != nil {
		s.upstreamError(w, r, err, "최신 회차를 확인할 수 없습니다.")
		return
	}
	var id string
	if len(runs) > 0 {
		id = runs[0].ID
	}
	s.render(w, r, "run-id", id, http.StatusOK)
}
