package boarddata

import (
	"context"
	"encoding/json"
	"log/slog"
	"math/big"
	"time"

	"github.com/mgh3326/factortrail/internal/board"
	"github.com/mgh3326/factortrail/internal/chartseries"
)

// These are the daily bar streams backing the stored pattern recorder. An
// episode with duplicate observations (e.g. a listing venue change) stays
// unknown rather than averaging two competing volumes for the same bar.
var diamondDailyVolumeSources = map[string]string{
	"kr": `SELECT time, volume FROM public.kr_candles_1d
	       WHERE symbol = e.symbol AND venue = 'KRX'
	         AND time BETWEEN e.start_at AND e.break_at`,
	"us": `SELECT time, volume FROM public.us_candles_1d
	       WHERE symbol = e.symbol AND time BETWEEN e.start_at AND e.break_at`,
	"upbit":   diamondCryptoDailyVolumes,
	"binance": diamondCryptoDailyVolumes,
}

// The Upbit daily writer and Fillwire's Binance spot adapter stamp these
// sources. The board reader can use candle provenance and the granted
// instrument keys without reading crypto_instruments.product.
const diamondCryptoDailyVolumes = `
	SELECT c.time, c.base_volume AS volume
	FROM public.crypto_candles_1d c
	JOIN public.crypto_instruments i ON i.id = c.instrument_id
	WHERE i.venue = $6 AND i.venue_symbol = e.symbol
	  AND c.source = CASE $6 WHEN 'upbit' THEN 'upbit' WHEN 'binance' THEN ` + binanceSpotDailySource + ` END
	  AND c.is_closed AND c.time BETWEEN e.start_at AND e.break_at`

const diamondDailyVolumePrefix = `
	SELECT e.idx, v.expansion_sum, v.expansion_count,
	       v.contraction_sum, v.contraction_count, v.breakout_volume
	FROM unnest($1::int[], $2::text[], $3::timestamptz[], $4::timestamptz[], $5::timestamptz[])
	    AS e(idx, symbol, start_at, apex_at, break_at)
	CROSS JOIN LATERAL (
	    SELECT (sum(volume) FILTER (WHERE time <= e.apex_at))::text AS expansion_sum,
	           count(*) FILTER (WHERE time <= e.apex_at) AS expansion_count,
	           (sum(volume) FILTER (WHERE time > e.apex_at AND time < e.break_at))::text AS contraction_sum,
	           count(*) FILTER (WHERE time > e.apex_at AND time < e.break_at) AS contraction_count,
	           (max(volume) FILTER (WHERE time = e.break_at))::text AS breakout_volume
	    FROM (`

const diamondDailyVolumeSuffix = `) AS bars
	    HAVING count(*) = count(DISTINCT time) AND count(*) = count(volume)
	       AND min(time) = e.start_at AND max(time) = e.break_at
	       AND count(*) FILTER (WHERE time = e.apex_at) = 1
	) AS v`

// enrichDiamondDailyVolume labels existing daily candidates from stored bars.
// The optional read leaves the stored page usable when evidence is unavailable.
func (p *Postgres) enrichDiamondDailyVolume(ctx context.Context, market string, events []board.PatternEvent) {
	if err := p.readDiamondDailyVolume(ctx, market, events); err != nil {
		slog.WarnContext(ctx, "stored diamond volume read failed", "market", market, "grant_missing", chartGrantMissing(err))
	}
}

func (p *Postgres) readDiamondDailyVolume(ctx context.Context, market string, events []board.PatternEvent) error {
	source := diamondDailyVolumeSources[market]
	if source == "" {
		return nil
	}
	var indices []int32
	var symbols []string
	var starts, apexes, breakouts []time.Time
	for i, event := range events {
		apex, ok := storedDiamondApex(event)
		if !ok {
			continue
		}
		indices = append(indices, int32(i))
		symbols = append(symbols, event.Symbol)
		starts, apexes, breakouts = append(starts, event.StartAt), append(apexes, apex), append(breakouts, *event.BreakoutAt)
	}
	if len(indices) == 0 {
		return nil
	}
	args := []any{indices, symbols, starts, apexes, breakouts}
	if market == "upbit" || market == "binance" {
		args = append(args, market)
	}
	rows, err := p.pool.Query(ctx, diamondDailyVolumePrefix+source+diamondDailyVolumeSuffix, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var index int32
		var expansion, contraction, breakout *string
		var nExpansion, nContraction int64
		if err := rows.Scan(&index, &expansion, &nExpansion, &contraction, &nContraction, &breakout); err != nil {
			return err
		}
		events[index].DiamondVolumeLabel = chartseries.DiamondVolumeLabel(
			diamondVolumeMean(expansion, nExpansion), diamondVolumeMean(contraction, nContraction), diamondVolumeMean(breakout, 1))
	}
	return rows.Err()
}

func storedDiamondApex(event board.PatternEvent) (time.Time, bool) {
	if event.BreakoutAt == nil || (event.Kind != chartseries.PatternDiamondTop && event.Kind != chartseries.PatternDiamondBottom) {
		return time.Time{}, false
	}
	var anchors struct {
		Upper time.Time `json:"upper_apex_date"`
		Lower time.Time `json:"lower_apex_date"`
		Label string    `json:"volume_label"`
	}
	if json.Unmarshal(event.Anchors, &anchors) != nil || anchors.Upper.IsZero() || anchors.Lower.IsZero() || anchors.Label != "" {
		return time.Time{}, false
	}
	apex := anchors.Upper
	if anchors.Lower.After(apex) {
		apex = anchors.Lower
	}
	return apex, anchors.Upper.After(event.StartAt) && anchors.Lower.After(event.StartAt) && apex.Before(*event.BreakoutAt)
}

func diamondVolumeMean(sum *string, count int64) *big.Rat {
	if sum == nil || count <= 0 {
		return nil
	}
	total, ok := new(big.Rat).SetString(*sum)
	if !ok {
		return nil
	}
	return total.Quo(total, big.NewRat(count, 1))
}
