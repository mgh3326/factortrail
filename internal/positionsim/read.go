package positionsim

import (
	"context"
	"math/big"
	"strings"
	"time"

	"github.com/mgh3326/factortrail/internal/markettime"
	"github.com/mgh3326/factortrail/internal/providers/chartapi"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// MaxSpan is the longest stretch of 1m bars one position reads (fourteen
// requests of one day). A position older than that is replayed up to it and
// says so.
const MaxSpan = 14 * 24 * time.Hour

// ReadMinutes reads the closed 1m bars a position needs, from the first minute
// that opens strictly after its first event to the last closed minute at now.
// A minute the API does not hold as confirmed or no_trade stops the read: the
// result covers the time before it and says why it stops (never a guess).
func ReadMinutes(ctx context.Context, src chartapi.Source, rows []predictions.PositionEventRow, now time.Time) Input {
	return ResumeMinutes(ctx, src, rows, now, Input{})
}

// ResumeMinutes is ReadMinutes for the same events, continuing from what an
// earlier read of them (prev) already holds: it asks the source only for the
// minutes from prev.Through on, so a poll of a position that is still waiting
// costs one request, and none within the same minute. A minute that was
// missing when prev was read is asked for again. prev must have been read for
// the same events (the caller keys it by them); a zero prev reads everything.
// prev is not modified.
func ResumeMinutes(ctx context.Context, src chartapi.Source, rows []predictions.PositionEventRow, now time.Time, prev Input) Input {
	in := Input{Events: rows}
	if len(rows) == 0 {
		return in
	}
	exchange, ticker, _ := strings.Cut(rows[0].Symbol, ":")
	series, err := chartapi.Route(exchange, ticker)
	start := rows[0].CreatedAt.Truncate(time.Minute).Add(time.Minute)
	in.Through = start
	if err != nil {
		in.Stall = "이 심볼의 1분봉을 읽을 수 없습니다"
		return in
	}
	end := now.UTC().Truncate(time.Minute)
	if end.Sub(start) > MaxSpan {
		end = start.Add(MaxSpan)
		in.Stall = "읽기 범위(14일)를 넘어 그 이후는 판단하지 않았습니다"
	}
	from := start
	if prev.Through.After(start) {
		// Copy with a full capacity cut so appending never writes into prev.
		in.Minutes = append(prev.Minutes[:len(prev.Minutes):len(prev.Minutes)], nil...)
		in.Through = prev.Through
		from = prev.Through
	}
	for from.Before(end) {
		to := from.Add(24 * time.Hour)
		if to.After(end) {
			to = end
		}
		resp, err := src.Bars(ctx, chartapi.Query{Market: series.Market, Venue: series.Venue, Symbol: series.Symbol, Interval: chartapi.Interval1m, From: from, To: to})
		if err != nil {
			in.Stall = "1분봉 읽기 실패"
			return in
		}
		byMinute := make(map[time.Time]chartapi.BarStatus, len(resp.Bars))
		for _, bs := range resp.Bars {
			byMinute[bs.Time.UTC()] = bs
		}
		for t := from; t.Before(to); t = t.Add(time.Minute) {
			bs, ok := byMinute[t]
			if !ok || (bs.Status != chartapi.StatusConfirmed && bs.Status != chartapi.StatusNoTrade) {
				in.Stall = "1분봉 미수집 " + t.In(markettime.KST).Format("01-02 15:04") + " KST"
				return in
			}
			in.Through = t.Add(time.Minute)
			if bs.Status == chartapi.StatusNoTrade {
				continue
			}
			mn, ok := minuteOf(t, bs.Bar)
			if !ok {
				in.Stall = "1분봉 가격 불명 " + t.In(markettime.KST).Format("01-02 15:04") + " KST"
				in.Through = t
				return in
			}
			in.Minutes = append(in.Minutes, mn)
		}
		from = to
	}
	return in
}

func minuteOf(open time.Time, b *chartapi.Bar) (Minute, bool) {
	if b == nil {
		return Minute{}, false
	}
	var v [4]*big.Rat
	for i, s := range []string{b.Open, b.High, b.Low, b.Close} {
		r, ok := new(big.Rat).SetString(s)
		if !ok || strings.ContainsAny(s, "/eE") {
			return Minute{}, false
		}
		v[i] = r
	}
	return Minute{Open: open, O: v[0], H: v[1], L: v[2], C: v[3]}, true
}
