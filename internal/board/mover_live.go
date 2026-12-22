package board

import (
	"context"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
	"github.com/mgh3326/factortrail/internal/providers/kistape"
)

const moverSnapshotTTL = 30 * time.Second

// moverFailureTTL is the short negative TTL for a failed movers read: the
// failure replays without a new read only for this long, so recovery is
// bounded by the next poll instead of the full snapshot TTL.
const moverFailureTTL = 5 * time.Second

type MoverTradeSource interface {
	Quote(symbol string) (kistape.Quote, bool)
}

// WithMoverTrades adds display-only trades and periodic refresh to the latest
// KR movers section. Stored candle metrics still use the database.
func WithMoverTrades(source MoverTradeSource) Option {
	return func(s *server) {
		s.moverTrades = source
		if s.moverSnapshot == nil {
			s.moverSnapshot = &moverSnapshot{}
		}
	}
}

type moverSnapshot struct {
	mu        sync.Mutex
	data      MoverData
	err       error
	fetchedAt time.Time
	failedAt  time.Time
	// inflight is non-nil while one refresh runs. Waiters keep serving the
	// previous snapshot instead of blocking on the remote read.
	inflight chan struct{}
}

func (c *moverSnapshot) fresh(now time.Time) bool {
	return !c.fetchedAt.IsZero() && now.Sub(c.fetchedAt) < moverSnapshotTTL &&
		c.fetchedAt.In(kst).Format(time.DateOnly) == now.In(kst).Format(time.DateOnly)
}

// read returns the mover data and whether a snapshot stored before this
// request answered it. An error is never reported as cached.
func (c *moverSnapshot) read(ctx context.Context, source MoverSource, now time.Time) (MoverData, bool, error) {
	c.mu.Lock()
	if err := ctx.Err(); err != nil {
		c.mu.Unlock()
		return MoverData{}, false, err
	}
	if c.fresh(now) {
		data, err := c.data, c.err
		c.mu.Unlock()
		return data, err == nil, err
	}
	if !c.failedAt.IsZero() && now.Sub(c.failedAt) < moverFailureTTL && tradingDay("kr", c.failedAt) == tradingDay("kr", now) {
		data, err := c.data, c.err
		c.mu.Unlock()
		return data, err == nil, err
	}
	if c.inflight != nil {
		if c.fetchedAt.IsZero() || tradingDay("kr", c.fetchedAt) != tradingDay("kr", now) {
			done := c.inflight
			c.mu.Unlock()
			select {
			case <-done:
				data, _, err := c.read(ctx, source, now)
				// Waiting for another request's read is not a stored snapshot:
				// its result was written after this request started.
				return data, false, err
			case <-ctx.Done():
				return MoverData{}, false, ctx.Err()
			}
		}
		data, err := c.data, c.err
		c.mu.Unlock()
		return data, err == nil, err
	}
	done := make(chan struct{})
	c.inflight = done
	c.mu.Unlock()

	data, err := source.ReadMovers(ctx, now)
	if err == nil {
		data.ReadAt = now
	}

	c.mu.Lock()
	if ctx.Err() != nil {
		close(done)
		c.inflight = nil
		c.mu.Unlock()
		return data, false, err
	}
	cached := false
	if err == nil {
		if !c.fetchedAt.IsZero() && c.data.Date != "" && c.data.Date == data.Date && len(data.Gaps) > 0 {
			data = mergeMoverGaps(c.data, c.fetchedAt, data)
		}
		c.data, c.err, c.fetchedAt = data, nil, now
		c.failedAt = time.Time{}
	} else if c.fetchedAt.IsZero() || tradingDay("kr", c.fetchedAt) != tradingDay("kr", now) {
		// No good snapshot yet: replay the failure briefly, then retry.
		c.data, c.err = data, err
		c.fetchedAt = time.Time{}
		c.failedAt = now
	} else {
		// Keep serving the last good snapshot; the next poll retries.
		c.data.ReadFailed = true
		c.failedAt = now
		cached = true
	}
	close(done)
	c.inflight = nil
	data, err = c.data, c.err
	c.mu.Unlock()
	return data, cached, err
}

type moverTrade struct {
	Price   int64
	At      time.Time
	Session string
	// Basis is the trade's trading day, session and source. Session above is
	// the KIS connection's label, not the market session.
	Basis string
}

func (s server) liveMovers(section *moverSection) *moverSection {
	if section == nil || s.moverTrades == nil {
		return section
	}
	now := nowFunc()
	if !KRRegularSessionOpen(now) {
		return section
	}
	available := 0
	var latest time.Time
	for i := range section.Rows {
		row := &section.Rows[i]
		quote, ok := s.moverTrades.Quote(row.Symbol)
		if !ok || quote.Kind != kistape.KindTrade || quote.Market != "kr" ||
			quote.Venue != kistape.VenueKRX || !kistape.ExpectedFrames(quote.Session) ||
			quote.Freshness != kistape.FreshnessFresh || quote.TradePrice <= 0 {
			continue
		}
		at := quote.ProviderTime.Time
		if at.After(now) || now.Sub(at) > kistape.DefaultStaleAfter ||
			currentSessionAt("kr", at) != "KRX 정규장" {
			continue
		}
		row.LiveTrade = &moverTrade{
			Price: quote.TradePrice, At: at.In(kst), Session: kistape.SessionLabel(quote.Session),
			// Only fresh KRX regular-session trades get this far.
			Basis: priceBasisText(tradingDay("kr", at), priceSessionName("KRX_REGULAR"), "Fillwire"),
		}
		if at.After(latest) {
			latest = at
		}
		available++
		if available == kistape.MaxSelection {
			break
		}
	}
	if !latest.IsZero() {
		section.FillwireTradeAt = latest.In(kst).Format("15:04:05")
	}
	return section
}

// moversMissingSource names the source a market's movers need and the board
// does not read. The board's mover inputs are the KRX stored minutes, the
// Fillwire trades and the KR momentum snapshots; none of them holds an Upbit
// coin (hk 8589).
func moversMissingSource(market string) string {
	if market != "upbit" {
		return ""
	}
	return "업비트 오늘 움직임을 만들 자료가 없습니다. 없는 자료: 업비트 코인별 시세 스냅샷(현재가·전일 대비·거래대금, 거래소 시각과 우리 수신 시각). 보드가 읽는 움직임 자료는 국내(KRX) 저장 분봉·Fillwire 체결·국내 모멘텀 스냅샷뿐입니다. 후보 점수표와 종목 상세는 그대로 볼 수 있습니다."
}

func (s server) moversPage(w http.ResponseWriter, r *http.Request) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	market := query.Get("market")
	if market == "" {
		market = "kr"
	}
	if market == "kr" && s.krResearch != nil {
		w.Header().Set("Referrer-Policy", "same-origin")
	}
	runID := query.Get("run")
	if !autotrader.ValidMarket(market) || (runID != "" && !autotrader.ValidRunID(runID)) {
		http.NotFound(w, r)
		return
	}
	fragment := r.Header.Get("HX-Request") == "true"
	page := moversPage{Market: market, RunID: runID}
	page.HasKRResearch = s.krResearch != nil
	page.Screens = screenLinks(market, runID, "movers", query)
	for _, m := range markets {
		// A stored run belongs to one market: switching markets drops it,
		// like the candidate market nav. Only the current market keeps it.
		preserved := runID
		if m != market {
			preserved = ""
		}
		page.Markets = append(page.Markets, link{
			Name: label(m), URL: moversScreenURL(m, preserved),
			Current: m == market,
		})
	}
	if market == "upbit" && s.upbitResearch != nil {
		if fragment {
			http.NotFound(w, r)
			return
		}
		page.Coin = s.loadCoinPanel(r.Context(), query.Get("coin_preset"))
		s.render(w, r, "movers-page", page, http.StatusOK)
		return
	}
	if missing := moversMissingSource(market); missing != "" {
		if fragment {
			http.NotFound(w, r)
			return
		}
		page.MissingSource = missing
		s.render(w, r, "movers-page", page, http.StatusOK)
		return
	}
	if s.movers == nil {
		if fragment {
			http.NotFound(w, r)
			return
		}
		page.NoSource = true
		s.render(w, r, "movers-page", page, http.StatusOK)
		return
	}
	section := s.liveMovers(s.moversSection(r.Context(), market))
	if section != nil && section.Market == "" {
		section.Market = market
	}
	page.Movers = section
	if fragment {
		if section == nil {
			http.NotFound(w, r)
			return
		}
		s.render(w, r, "movers", section, http.StatusOK)
		return
	}
	s.render(w, r, "movers-page", page, http.StatusOK)
}
