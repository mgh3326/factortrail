package board

import (
	"cmp"
	"fmt"
	"math"
	"math/big"
	"slices"
	"strings"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

type journalMetrics struct {
	count, wins, results, knownR, knownReturn int
	sumR, sumReturn                           big.Rat
}

func (m *journalMetrics) add(d predictions.TradeJournalDerived) {
	m.count++
	if d.R != nil {
		m.knownR++
		m.sumR.Add(&m.sumR, d.R)
	}
	if d.ReturnPct != nil {
		m.knownReturn++
		m.sumReturn.Add(&m.sumReturn, d.ReturnPct)
	}
	result := d.Result
	if result == "" && d.PnL != nil {
		result = [...]string{"loss", "draw", "win"}[d.PnL.Sign()+1]
	}
	if result != "" {
		m.results++
		if result == "win" {
			m.wins++
		}
	}
}

func journalAverage(total *big.Rat, count int) *big.Rat {
	if count == 0 {
		return nil
	}
	return new(big.Rat).Quo(total, big.NewRat(int64(count), 1))
}

func journalMetricText(value *big.Rat, suffix string) string {
	if value == nil {
		return "—"
	}
	return rrRounded(value) + suffix
}

func (m *journalMetrics) WinRate() string {
	return journalMetricText(journalAverage(big.NewRat(int64(m.wins)*100, 1), m.results), "%")
}

type journalSetupRow struct {
	Tags, Reliability, AvgR, AvgReturn string
	Count                              int
	WinRate                            string
	r                                  *big.Rat
}

func journalSetups(entries []predictions.TradeJournalEntry) []journalSetupRow {
	combinations := make(map[[3]string]*journalMetrics)
	for _, entry := range entries {
		tags := slices.Clone(entry.SetupTags)
		slices.Sort(tags)
		tags = slices.Compact(tags)
		d := predictions.DeriveTradeJournal(entry)
		add := func(key [3]string) {
			if combinations[key] == nil {
				combinations[key] = new(journalMetrics)
			}
			combinations[key].add(d)
		}
		for i, a := range tags {
			add([3]string{a})
			for j, b := range tags[i+1:] {
				add([3]string{a, b})
				for _, c := range tags[i+j+2:] {
					add([3]string{a, b, c})
				}
			}
		}
	}
	var rows []journalSetupRow
	for key, m := range combinations {
		if m.count < 5 {
			continue
		}
		reliability := "참고"
		switch {
		case m.count >= 20:
			reliability = "높음"
		case m.count >= 10:
			reliability = "보통"
		}
		r := journalAverage(&m.sumR, m.knownR)
		tags := strings.TrimRight(strings.Join(key[:], "\x00"), "\x00")
		rows = append(rows, journalSetupRow{
			Tags: journalTagText(strings.Split(tags, "\x00")), Reliability: reliability,
			Count: m.count, WinRate: m.WinRate(), r: r, AvgR: journalMetricText(r, "R"),
			AvgReturn: journalMetricText(journalAverage(&m.sumReturn, m.knownReturn), "%"),
		})
	}
	slices.SortFunc(rows, func(a, b journalSetupRow) int {
		switch {
		case a.r != nil && b.r != nil:
			if ranking := b.r.Cmp(a.r); ranking != 0 {
				return ranking
			}
		case a.r != nil:
			return -1
		case b.r != nil:
			return 1
		}
		return cmp.Compare(a.Tags, b.Tags)
	})
	return rows
}

type journalPnLRow struct {
	Label, PnL, Tone string
	Weekday          int
}

type journalHeatmapMonth struct {
	Label string
	Days  []journalPnLRow
}

type journalCurrencyView struct {
	Months                                              []journalHeatmapMonth
	Currency, PnL, Drawdown, ProfitFactor, AvgR, Points string
	Count, UnknownR                                     int
	WinRate                                             string
	Symbols, Styles, Emotions                           []journalPnLRow
}

type journalRealization struct {
	entry predictions.TradeJournalEntry
	at    time.Time
}

func journalDashboard(entries []predictions.TradeJournalEntry, start, now time.Time) []journalCurrencyView {
	groups := make(map[string][]journalRealization)
	for _, entry := range entries {
		at := entry.OpenedAt
		if entry.ClosedAt != nil {
			at = *entry.ClosedAt
		} else if entry.ExitPrice == "" && entry.PnL == "" {
			continue
		}
		if at.Before(start) || at.After(now) {
			continue
		}
		groups[entry.Currency] = append(groups[entry.Currency], journalRealization{entry, at})
	}
	var views []journalCurrencyView
	for currency, trades := range groups {
		slices.SortFunc(trades, func(a, b journalRealization) int {
			if ordered := a.at.Compare(b.at); ordered != 0 {
				return ordered
			}
			return cmp.Compare(a.entry.EntryID, b.entry.EntryID)
		})
		views = append(views, journalCurrency(currency, trades))
	}
	slices.SortFunc(views, func(a, b journalCurrencyView) int { return cmp.Compare(a.Currency, b.Currency) })
	return views
}

func journalCurrency(currency string, trades []journalRealization) journalCurrencyView {
	var metrics journalMetrics
	var total, peak, drawdown, gains, losses big.Rat
	daily, symbols, styles, emotions := make(map[string]*big.Rat), make(map[string]*big.Rat), make(map[string]*big.Rat), make(map[string]*big.Rat)
	add := func(group map[string]*big.Rat, key string, pnl *big.Rat) {
		if group[key] == nil {
			group[key] = new(big.Rat)
		}
		group[key].Add(group[key], pnl)
	}
	points := []*big.Rat{new(big.Rat)}
	for _, trade := range trades {
		entry := trade.entry
		d := predictions.DeriveTradeJournal(entry)
		metrics.add(d)
		if d.PnL == nil {
			continue
		}
		total.Add(&total, d.PnL)
		if total.Cmp(&peak) > 0 {
			peak.Set(&total)
		}
		drop := new(big.Rat).Sub(&peak, &total)
		if drop.Cmp(&drawdown) > 0 {
			drawdown.Set(drop)
		}
		if d.PnL.Sign() > 0 {
			gains.Add(&gains, d.PnL)
		} else {
			losses.Sub(&losses, d.PnL)
		}
		points = append(points, new(big.Rat).Set(&total))
		add(daily, trade.at.In(kst).Format(time.DateOnly), d.PnL)
		add(symbols, entry.Symbol, d.PnL)
		add(styles, journalOptionalLabel(journalStyleLabels, entry.Style, entry.Style), d.PnL)
		add(emotions, journalOptionalLabel(journalEmotionLabels, entry.Emotion, entry.Emotion), d.PnL)
	}
	view := journalCurrencyView{Currency: currency, Count: metrics.count, UnknownR: metrics.count - metrics.knownR,
		ProfitFactor: "—", PnL: "—", Drawdown: "—", AvgR: journalMetricText(journalAverage(&metrics.sumR, metrics.knownR), "R"),
		WinRate: metrics.WinRate(), Months: journalHeatmap(daily),
		Symbols: journalPnLRows(symbols), Styles: journalPnLRows(styles), Emotions: journalPnLRows(emotions)}
	if len(points) > 1 {
		view.PnL, view.Drawdown = rrText(&total), rrText(&drawdown)
		view.Points = journalChartPoints(points)
	}
	switch {
	case losses.Sign() > 0:
		view.ProfitFactor = rrRounded(new(big.Rat).Quo(&gains, &losses))
	case gains.Sign() > 0:
		view.ProfitFactor = "∞"
	}
	return view
}

func journalPnLRows(values map[string]*big.Rat) []journalPnLRow {
	var rows []journalPnLRow
	for label, value := range values {
		rows = append(rows, journalPnLRow{Label: label, PnL: rrText(value)})
	}
	slices.SortFunc(rows, func(a, b journalPnLRow) int { return cmp.Compare(a.Label, b.Label) })
	return rows
}

func journalHeatmap(values map[string]*big.Rat) []journalHeatmapMonth {
	rows := journalPnLRows(values)
	if len(rows) == 0 {
		return nil
	}
	var highest big.Rat
	for _, value := range values {
		absolute := new(big.Rat).Abs(value)
		if absolute.Cmp(&highest) > 0 {
			highest.Set(absolute)
		}
	}
	var months []journalHeatmapMonth
	for _, row := range rows {
		date, err := time.Parse(time.DateOnly, row.Label)
		if err != nil {
			continue
		}
		month := date.Format("2006-01")
		if len(months) > 0 && months[len(months)-1].Label == month {
			continue
		}
		first := time.Date(date.Year(), date.Month(), 1, 0, 0, 0, 0, time.UTC)
		view := journalHeatmapMonth{Label: month}
		for day := first; day.Month() == first.Month(); day = day.AddDate(0, 0, 1) {
			key := day.Format(time.DateOnly)
			cell := journalPnLRow{Label: key, PnL: "—", Tone: "none", Weekday: (int(day.Weekday())+6)%7 + 1}
			if value := values[key]; value != nil {
				cell.PnL, cell.Tone = rrText(value), "flat"
				if value.Sign() != 0 {
					ratio, _ := new(big.Rat).Quo(new(big.Rat).Abs(value), &highest).Float64()
					prefix := "gain"
					if value.Sign() < 0 {
						prefix = "loss"
					}
					cell.Tone = fmt.Sprintf("%s-%d", prefix, max(1, int(math.Ceil(ratio*3))))
				}
			}
			view.Days = append(view.Days, cell)
		}
		months = append(months, view)
	}
	return months
}

func journalChartPoints(points []*big.Rat) string {
	low := slices.MinFunc(points, (*big.Rat).Cmp)
	high := slices.MaxFunc(points, (*big.Rat).Cmp)
	span := new(big.Rat).Sub(high, low)
	var coordinates strings.Builder
	for i, value := range points {
		y := 60.0
		if span.Sign() > 0 {
			relative := new(big.Rat).Sub(value, low)
			relative.Quo(relative, span)
			fraction, _ := relative.Float64()
			y = 115 - fraction*110
		}
		fmt.Fprintf(&coordinates, "%.2f,%.2f ", 5+float64(i)*490/float64(len(points)-1), y)
	}
	return strings.TrimSpace(coordinates.String())
}
