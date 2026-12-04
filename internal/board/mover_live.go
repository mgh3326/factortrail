package board

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/kistape"
)

const moverSnapshotTTL = 30 * time.Second

type MoverTradeSource interface {
	Quote(symbol string) (kistape.Quote, bool)
}

// WithMoverTrades adds display-only trades and periodic refresh to the latest
// KR movers section. Stored candle metrics still use the database.
func WithMoverTrades(source MoverTradeSource) Option {
	return func(s *server) {
		s.moverTrades = source
		s.moverSnapshot = &moverSnapshot{}
	}
}

type moverSnapshot struct {
	mu        sync.Mutex
	data      MoverData
	err       error
	fetchedAt time.Time
}

func (c *moverSnapshot) read(ctx context.Context, source MoverSource, now time.Time) (MoverData, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return MoverData{}, err
	}
	if !c.fetchedAt.IsZero() && now.Sub(c.fetchedAt) < moverSnapshotTTL &&
		c.fetchedAt.In(kst).Format(time.DateOnly) == now.In(kst).Format(time.DateOnly) {
		return c.data, c.err
	}
	data, err := source.ReadMovers(ctx, now)
	if ctx.Err() == nil {
		c.data, c.err, c.fetchedAt = data, err, now
	}
	return data, err
}

type moverTrade struct {
	Price   int64
	At      time.Time
	Session string
}

func (s server) liveMovers(section *moverSection) *moverSection {
	if section == nil || s.moverTrades == nil {
		return section
	}
	section.Refresh = true
	now := nowFunc()
	if currentSessionAt("kr", now) != "KRX 정규장" {
		return section
	}
	available := 0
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
		row.LiveTrade = &moverTrade{Price: quote.TradePrice, At: at.In(kst), Session: kistape.SessionLabel(quote.Session)}
		available++
		if available == kistape.MaxSelection {
			break
		}
	}
	return section
}

func (s server) moversFragment(w http.ResponseWriter, r *http.Request) {
	if s.movers == nil || s.moverTrades == nil {
		http.NotFound(w, r)
		return
	}
	section := s.liveMovers(s.moversSection(r.Context(), "kr"))
	s.render(w, r, "movers", section, http.StatusOK)
}
