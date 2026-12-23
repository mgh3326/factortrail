package board

import (
	"context"
	"crypto/sha256"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/mgh3326/factortrail/internal/memo"
)

// The chart side of the false-breakout candidates (hk 9145): markers on the
// confirmation bars, rows under the chart and a cache of the detector's answer.

const (
	// fakeoutChartRows is how many of the newest signals the chart page shows
	// before the expander.
	fakeoutChartRows = 10
	// fakeoutCacheEntries holds one answer per symbol of the candidate list's
	// universes and the charts being viewed.
	fakeoutCacheEntries = 1200
)

// fakeoutState shares one detection among the views of one chart. Detection
// replays pattern-v1 bar by bar, and its answer changes only when a bar
// closes or a saved line changes.
type fakeoutState struct {
	cache memo.Cache[fakeoutKey, []fakeoutCandidate]
	// scans holds the candidate list of each market and timeframe.
	scans memo.Cache[patternGroup, fakeoutScan]
}

type fakeoutKey struct {
	market, symbol, tf string
	window             int
	inputs             [sha256.Size]byte
}

func newFakeoutState() *fakeoutState {
	return &fakeoutState{
		cache: memo.Cache[fakeoutKey, []fakeoutCandidate]{Max: fakeoutCacheEntries},
		scans: memo.Cache[patternGroup, fakeoutScan]{TTL: patternCacheTTL, Max: len(patternGroups), Now: readClock},
	}
}

// jFakeout marks a confirmation bar, once per direction.
type jFakeout struct {
	T    int64 `json:"t"`
	Bull bool  `json:"bull"` // a bear trap, long
}

type fakeoutStructure struct{ Kind, KindLabel, Name, Price string }

// fakeoutRow is one confirmation bar and direction: entry, stop, TP1 and the
// outcome are the same for every structure it took back.
type fakeoutRow struct {
	At                                 time.Time
	Time, Direction, DirectionKey      string
	Structures                         []fakeoutStructure
	Entry, Stop, Target, TargetName, R string
	Outcome                            string
}

// RecentFakeouts is the part of the signals the chart page lists.
func (v chartView) RecentFakeouts() []fakeoutRow {
	return v.FakeoutRows[:min(len(v.FakeoutRows), fakeoutChartRows)]
}

// OlderFakeouts are the rest, behind an expander: every marked bar has a row.
func (v chartView) OlderFakeouts() []fakeoutRow {
	return v.FakeoutRows[len(v.RecentFakeouts()):]
}

var fakeoutDirectionText = map[string]string{"bull": "하락 함정 · 롱", "bear": "상승 함정 · 숏"}

func structKindLabel(key string) string {
	for _, k := range structKinds {
		if k.Key == key {
			return k.Label
		}
	}
	return key
}

// windowStart is the index of the oldest of the last n completed bars; every
// bar for n 0.
func windowStart(bars []chartBar, now time.Time, n int) int {
	if n <= 0 {
		return 0
	}
	for i := len(bars) - 1; i >= 0; i-- {
		if completedBar(bars[i], now) {
			if n--; n == 0 {
				return i
			}
		}
	}
	return 0
}

// fakeoutInputs identifies everything the detector reads. A bar still open is
// left out: it cannot be a signal or part of an outcome.
func fakeoutInputs(d *chartData, in chartInput) (sum [sha256.Size]byte) {
	h := sha256.New()
	fmt.Fprintln(h, in.continuous, len(in.bars) > 0 && d.slots != nil && d.slots.continuous)
	for _, b := range in.series { // the bars before the window
		if len(in.bars) == 0 || !b.At.Before(in.bars[0].At) {
			break
		}
		fmt.Fprintln(h, b.At.Unix(), b.End.Unix(), b.Venue, b.Segment, b.High, b.Low, b.Close, b.Complete, b.EndsSeries, b.NoTradeGap)
	}
	for _, b := range in.bars {
		if b.End.After(in.now) {
			continue
		}
		fmt.Fprintln(h, b.At.Unix(), b.End.Unix(), b.OpenS, b.HighS, b.LowS, b.CloseS, b.VolumeS, b.Known, b.Partial, b.Follows, b.EndsSeries, b.NoTradeGap)
	}
	for _, p := range in.pivots {
		if price, ok := confirmedPivot(p, in.now); ok {
			fmt.Fprintln(h, p.Kind, price.RatString(), p.BarTime.Unix(), p.ConfirmedAt.Unix())
		}
	}
	for _, row := range in.lines {
		fmt.Fprint(h, row.ID, " ", drawnAt(row).UnixNano(), row.Kind)
		if row.Label != nil {
			fmt.Fprint(h, " ", strconv.Quote(*row.Label))
		}
		for _, a := range row.Anchors {
			fmt.Fprint(h, " ", a.At.Unix(), " ", a.Price)
		}
		fmt.Fprintln(h)
	}
	h.Sum(sum[:0])
	return sum
}

// addFakeouts puts the candidates of the built chart on the view. It does
// nothing on a server copy without the detector (other scans of the chart) or
// on a replay.
func (s server) addFakeouts(ctx context.Context, v *chartView, in chartInput) {
	if s.fakeouts == nil || v.Data == nil || v.Practice != nil {
		return
	}
	v.FakeoutOn = true
	d := v.Data
	key := fakeoutKey{market: v.Market, symbol: v.Symbol, tf: v.TF, window: s.fakeoutWindow, inputs: fakeoutInputs(d, in)}
	candidates, err := s.fakeouts.cache.Get(ctx, key, func(context.Context) ([]fakeoutCandidate, error) {
		return detectFakeouts(d, in, windowStart(in.bars, in.now, s.fakeoutWindow)), nil
	})
	if err != nil {
		v.FakeoutErr = "거짓 돌파 후보를 시간 안에 계산하지 못했습니다"
		v.Notes = append(v.Notes, v.FakeoutErr)
		return
	}
	v.FakeoutRows = fakeoutRows(candidates, d.Currency, v.TF)
	for i := len(v.FakeoutRows) - 1; i >= 0; i-- {
		row := v.FakeoutRows[i]
		d.Fakeouts = append(d.Fakeouts, jFakeout{T: row.At.Unix(), Bull: row.DirectionKey == "bull"})
	}
}

// fakeoutRows groups the candidates, oldest first, into rows newest first.
func fakeoutRows(candidates []fakeoutCandidate, currency, tf string) []fakeoutRow {
	show := func(text string) string { return displayNumber(text, currency, displayPrice) }
	var rows []fakeoutRow
	for i, c := range candidates {
		if i == 0 || !c.At.Equal(candidates[i-1].At) || c.Direction != candidates[i-1].Direction {
			row := fakeoutRow{At: c.At, Time: chartTime(c.At, tf), Direction: fakeoutDirectionText[c.Direction],
				DirectionKey: c.Direction, Stop: show(ratString(c.Stop)), Target: "—", R: "—", Outcome: fakeoutOutcomeText(c.Outcome)}
			switch {
			case c.Outcome.Entry != "":
				row.Entry = show(c.Outcome.Entry)
			case c.Outcome.Event.Key == "unavailable":
				row.Entry = "—"
			default:
				row.Entry = "다음 봉 마감 대기"
			}
			if c.Target != nil {
				row.Target, row.TargetName = show(ratString(c.Target)), c.TargetName
			}
			if r, fromClose, ok := fakeoutReward(c); ok {
				row.R = r
				if fromClose {
					row.R += " (종가 기준)"
				}
			}
			rows = append(rows, row)
		}
		last := &rows[len(rows)-1]
		last.Structures = append(last.Structures, fakeoutStructure{Kind: c.Kind, KindLabel: structKindLabel(c.Kind),
			Name: c.Structure, Price: show(ratString(c.Level))})
	}
	slices.Reverse(rows)
	return rows
}

func fakeoutOutcomeText(o fakeoutOutcome) string {
	switch o.Event.Key {
	case "no_target":
		return "목표 구조 없음 · 판정 안 함"
	case "unavailable":
		return "봉 자료 부족"
	}
	text := practiceLabels[o.Event.Key]
	if o.Event.Key == "pending" && o.TP1 {
		text = "1차 익절 · 나머지 관찰 중"
	}
	if o.R != "" && (o.Event.Key != "pending" || o.TP1) {
		text += " · " + o.R + "R"
	}
	if o.Ambiguous {
		text += " · 같은 봉에서 손절·목표 모두 닿아 손절로 판정"
	}
	return text
}
