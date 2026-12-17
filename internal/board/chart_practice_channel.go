package board

import (
	"net/http"
	"sort"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

type practiceChannelChoices struct {
	Touch, BullRetest, BearRetest *predictions.PracticeChannelPlan
	TouchDirection                string
}

// channelPracticeChoices uses the same validated candidate that replay plots.
// Its geometry and the available liquidity are frozen before observation.
func channelPracticeChoices(d *chartData, pivots []chartseries.Pivot, cutoff time.Time) practiceChannelChoices {
	var choices practiceChannelChoices
	if d == nil || d.Chan == nil || d.Chan.geometry == nil {
		return choices
	}
	ch := d.Chan.geometry
	last := len(d.Bars) - 1
	upper, lower := ch.Upper.At(last), ch.Lower.At(last)
	plan := predictions.PracticeChannelPlan{
		Upper: upper.RatString(), Lower: lower.RatString(), Slope: ch.Upper.Slope.RatString(),
	}
	bullOpen, bearOpen, touchOpen := true, true, true
	for i := ch.Last + 1; i <= last; i++ {
		bar := d.Bars[i]
		high, highOK := exactPrice(bar.H)
		low, lowOK := exactPrice(bar.L)
		closePrice, closeOK := exactPrice(bar.C)
		if bar.S != "ok" || bar.gapBefore || !highOK || !lowOK || !closeOK {
			return choices
		}
		upper, lower := ch.Upper.At(i), ch.Lower.At(i)
		bullOpen = bullOpen && closePrice.Cmp(upper) <= 0
		bearOpen = bearOpen && closePrice.Cmp(lower) >= 0
		if ch.Rising {
			touchOpen = touchOpen && high.Cmp(upper) < 0
		} else {
			touchOpen = touchOpen && low.Cmp(lower) > 0
		}
	}
	// A fourth touch is on the side opposite the third pivot and fades
	// the channel's trend: upper in a rising channel, lower in a falling one.
	if touchOpen && ch.Rising != ch.LastHigh {
		direction := "bull"
		if ch.Rising {
			direction = "bear"
		}
		if channelBoundsReadable(predictions.PracticeChannelTouch, direction, upper, lower, false, false) {
			choices.Touch, choices.TouchDirection = &plan, direction
		}
	}
	if bullOpen && channelBoundsReadable(predictions.PracticeChannelRetest, "bull", upper, lower, false, false) {
		bull := plan
		bull.Liquidity = channelLiquidity(d.Bars, pivots, cutoff, "bull")
		if len(bull.Liquidity) != 0 {
			choices.BullRetest = &bull
		}
	}
	if bearOpen && channelBoundsReadable(predictions.PracticeChannelRetest, "bear", upper, lower, false, false) {
		bear := plan
		bear.Liquidity = channelLiquidity(d.Bars, pivots, cutoff, "bear")
		if len(bear.Liquidity) != 0 {
			choices.BearRetest = &bear
		}
	}
	return choices
}

// A retest target needs a confirmed swing and an uninterrupted record
// of later wicks below a swing high or above a swing low.
func channelLiquidity(bars []jBar, pivots []chartseries.Pivot, cutoff time.Time, direction string) []string {
	var levels []string
	for _, pivot := range pivots {
		if (pivot.Kind == "high") != (direction == "bull") ||
			pivot.ConfirmedAt.IsZero() || pivot.ConfirmedAt.After(cutoff) {
			continue
		}
		level, ok := exactPrice(pivot.Price)
		if !ok || level.Sign() <= 0 {
			continue
		}
		pivotTime := pivot.At.Unix()
		at := sort.Search(len(bars), func(i int) bool { return bars[i].T >= pivotTime })
		if at == len(bars) || bars[at].T != pivotTime || bars[at].S != "ok" {
			continue
		}
		available := true
		for _, bar := range bars[at+1:] {
			wick := bar.H
			if direction == "bear" {
				wick = bar.L
			}
			price, ok := exactPrice(wick)
			if bar.S != "ok" || bar.gapBefore || !ok || fakeoutCompare(direction, price, level) >= 0 {
				available = false
				break
			}
		}
		if available {
			levels = append(levels, pivot.Price)
		}
	}
	return levels
}

func (p practiceChannelChoices) plan(kind, direction string) *predictions.PracticeChannelPlan {
	if kind == predictions.PracticeChannelTouch && direction == p.TouchDirection {
		return p.Touch
	}
	if kind == predictions.PracticeChannelRetest {
		switch direction {
		case "bull":
			return p.BullRetest
		case "bear":
			return p.BearRetest
		}
	}
	return nil
}

func (s server) savePracticeChannel(w http.ResponseWriter, r *http.Request, v *chartView, cursor chartBar) int {
	p := v.Practice
	row := predictions.PracticeRow{Market: v.Market, Symbol: v.Symbol, TF: v.TF, CursorAt: cursor.At,
		Kind: form(r, "kind"), Direction: form(r, "direction"), Note: form(r, "note")}
	row.Channel = p.ChannelChoices.plan(row.Kind, row.Direction)
	row.Deadline, _ = strconv.Atoi(form(r, "deadline"))
	if !p.CanSave || p.Cursor != r.URL.Query().Get("cursor") || row.Channel == nil ||
		row.Deadline < 1 || row.Deadline > predictions.PracticeMaxDeadline ||
		!utf8.ValidString(row.Note) || utf8.RuneCountInString(row.Note) > 500 {
		p.Message = "유효한 채널, 셋업 방향과 관찰 기한을 확인하세요."
		return http.StatusUnprocessableEntity
	}
	if !practiceOwner(r, &row) {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return http.StatusUnauthorized
	}
	if err := s.practice.InsertPractice(r.Context(), row); err != nil {
		p.Message = "연습 기록을 저장하지 못했습니다."
		return http.StatusServiceUnavailable
	}
	http.Redirect(w, r, practiceURL(v.Market, v.Symbol, v.TF, p.Cursor, 0), http.StatusSeeOther)
	return http.StatusSeeOther
}
