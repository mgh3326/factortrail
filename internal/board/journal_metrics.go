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
	count, knownR, knownReturn int
	wins, breakeven, losses    int
	undecided                  int
	sumR, sumReturn            big.Rat
}

// journalClosed reports whether a trade has an exit: a close time, an exit
// price or a profit and loss.
func journalClosed(e predictions.TradeJournalEntry) bool {
	return e.ClosedAt != nil || e.ExitPrice != "" || e.PnL != ""
}

// add counts one trade. Its outcome is the win, draw or loss that 승률 uses;
// a closed trade without one is undecided and in none of the three.
func (m *journalMetrics) add(d predictions.TradeJournalDerived, closed bool) {
	m.count++
	if d.R != nil {
		m.knownR++
		m.sumR.Add(&m.sumR, d.R)
	}
	if d.ReturnPct != nil {
		m.knownReturn++
		m.sumReturn.Add(&m.sumReturn, d.ReturnPct)
	}
	switch d.Outcome() {
	case "win":
		m.wins++
	case "draw":
		m.breakeven++
	case "loss":
		m.losses++
	default:
		if closed {
			m.undecided++
		}
	}
}

// judged is the 승률 denominator: the trades with a win, draw or loss.
func (m *journalMetrics) judged() int {
	return m.wins + m.breakeven + m.losses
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
	return journalMetricText(journalAverage(big.NewRat(int64(m.wins)*100, 1), m.judged()), "%")
}

type journalSetupKey [3]string

func journalSetupKeys(labels []string) []journalSetupKey {
	tags := slices.Clone(labels)
	slices.Sort(tags)
	tags = slices.Compact(tags)
	var keys []journalSetupKey
	for i, a := range tags {
		keys = append(keys, journalSetupKey{a})
		for j, b := range tags[i+1:] {
			keys = append(keys, journalSetupKey{a, b})
			for _, c := range tags[i+j+2:] {
				keys = append(keys, journalSetupKey{a, b, c})
			}
		}
	}
	return keys
}

type journalSetupRow struct {
	Tags, Reliability, AvgR, AvgReturn string
	Count                              int
	Wins, Losses, Breakeven, Undecided int
	WinRate                            string
	key                                journalSetupKey
	r                                  *big.Rat
}

func journalSetupPriceRow(key journalSetupKey, m *journalMetrics) journalSetupRow {
	reliability := "참고"
	switch {
	case m.count >= 20:
		reliability = "높음"
	case m.count >= 10:
		reliability = "보통"
	}
	r := journalAverage(&m.sumR, m.knownR)
	tags := strings.TrimRight(strings.Join(key[:], "\x00"), "\x00")
	return journalSetupRow{
		key: key, Tags: journalTagText(strings.Split(tags, "\x00")), Reliability: reliability,
		Count: m.count, Wins: m.wins, Losses: m.losses, Breakeven: m.breakeven, Undecided: m.undecided,
		WinRate: m.WinRate(), r: r, AvgR: journalMetricText(r, "R"),
		AvgReturn: journalMetricText(journalAverage(&m.sumReturn, m.knownReturn), "%"),
	}
}

func journalSetups(entries []predictions.TradeJournalEntry) []journalSetupRow {
	combinations := make(map[journalSetupKey]*journalMetrics)
	for _, entry := range entries {
		d := predictions.DeriveTradeJournal(entry)
		for _, key := range journalSetupKeys(entry.SetupTags) {
			if combinations[key] == nil {
				combinations[key] = new(journalMetrics)
			}
			combinations[key].add(d, journalClosed(entry))
		}
	}
	var rows []journalSetupRow
	for key, m := range combinations {
		if m.count >= 5 {
			rows = append(rows, journalSetupPriceRow(key, m))
		}
	}
	slices.SortFunc(rows, func(a, b journalSetupRow) int {
		if ranking := journalRankR(a.r, b.r); ranking != 0 {
			return ranking
		}
		return cmp.Compare(a.Tags, b.Tags)
	})
	return rows
}

func journalRankR(a, b *big.Rat) int {
	switch {
	case a != nil && b != nil:
		return b.Cmp(a)
	case a != nil:
		return -1
	case b != nil:
		return 1
	default:
		return 0
	}
}

type journalSetupPeriod struct {
	count, known int
	sum          big.Rat
}

func (p *journalSetupPeriod) add(r *big.Rat) {
	p.count++
	if r != nil {
		p.known++
		p.sum.Add(&p.sum, r)
	}
}

func (p *journalSetupPeriod) average() *big.Rat {
	return journalAverage(&p.sum, p.known)
}

type journalSetupStats struct {
	price           journalMetrics
	recent, earlier journalSetupPeriod
	skips, missed   int
	other           int
}

// add counts a closed trade's net R into the recent or earlier period. The
// win, draw and loss columns come from price, which 승률 also reads.
func (s *journalSetupStats) add(d predictions.TradeJournalDerived) {
	period := &s.recent
	if period.count >= 10 {
		period = &s.earlier
	}
	period.add(d.NetR)
}

type journalSetupAnalysisRow struct {
	journalSetupRow
	RegimeLabel, AvgNetR, RecentR, EarlierR              string
	Candidates, Taken, Skips, Missed                     int
	RecentCount, EarlierCount, RecentKnown, EarlierKnown int
	Declining                                            bool
	netR                                                 *big.Rat
}

func (s *journalSetupStats) row(price journalSetupRow, regimeLabel string) journalSetupAnalysisRow {
	recent, earlier := s.recent.average(), s.earlier.average()
	total := new(big.Rat).Add(&s.recent.sum, &s.earlier.sum)
	net := journalAverage(total, s.recent.known+s.earlier.known)
	declining := s.recent.known >= 5 && s.earlier.known >= 5 &&
		new(big.Rat).Sub(earlier, recent).Cmp(big.NewRat(1, 2)) > 0
	return journalSetupAnalysisRow{
		journalSetupRow: price, RegimeLabel: regimeLabel, netR: net, AvgNetR: journalMetricText(net, "R"),
		Candidates: s.recent.count + s.earlier.count + s.skips + s.missed + s.other, Taken: s.recent.count + s.earlier.count, Skips: s.skips, Missed: s.missed,
		RecentCount: s.recent.count, EarlierCount: s.earlier.count, RecentKnown: s.recent.known, EarlierKnown: s.earlier.known, Declining: declining,
		RecentR: journalMetricText(recent, "R"), EarlierR: journalMetricText(earlier, "R"),
	}
}

func journalSetupAnalysis(entries []predictions.TradeJournalEntry, nonEntries []predictions.TradeJournalNonEntry, filter string) []journalSetupAnalysisRow {
	var closed, recorded []predictions.TradeJournalEntry
	for _, e := range entries {
		if e.Deleted {
			continue
		}
		recorded = append(recorded, e)
		if journalClosed(e) {
			closed = append(closed, e)
		}
	}
	realizedAt := func(e predictions.TradeJournalEntry) time.Time {
		if e.ClosedAt != nil {
			return *e.ClosedAt
		}
		return e.OpenedAt
	}
	slices.SortFunc(closed, func(a, b predictions.TradeJournalEntry) int {
		if order := realizedAt(b).Compare(realizedAt(a)); order != 0 {
			return order
		}
		return cmp.Compare(b.EntryID, a.EntryID)
	})

	type group struct {
		key    journalSetupKey
		regime string
	}
	stats := make(map[group]*journalSetupStats)
	get := func(key journalSetupKey, regime string) *journalSetupStats {
		g := group{key, regime}
		if stats[g] == nil {
			stats[g] = new(journalSetupStats)
		}
		return stats[g]
	}
	for _, e := range recorded {
		d := predictions.DeriveTradeJournal(e)
		regime := predictions.TradeJournalRegimeOrUnknown(e.Regime)
		for _, key := range journalSetupKeys(e.SetupTags) {
			get(key, regime).price.add(d, journalClosed(e))
		}
	}
	for _, e := range closed {
		d := predictions.DeriveTradeJournal(e)
		regime := predictions.TradeJournalRegimeOrUnknown(e.Regime)
		for _, key := range journalSetupKeys(e.SetupTags) {
			get(key, "").add(d)
			get(key, regime).add(d)
		}
	}
	for _, e := range nonEntries {
		regime := predictions.TradeJournalRegimeOrUnknown(e.Regime)
		for _, key := range journalSetupKeys(e.SetupTags) {
			for _, bucket := range []string{"", regime} {
				s := get(key, bucket)
				switch e.Reason {
				case "rule_kept_skip":
					s.skips++
				case "missed":
					s.missed++
				default:
					s.other++
				}
			}
		}
	}

	var rows []journalSetupAnalysisRow
	for _, price := range journalSetups(recorded) {
		if filter == "" {
			rows = append(rows, get(price.key, "").row(price, "전체"))
		}
		for _, regime := range predictions.TradeJournalRegimes() {
			s := stats[group{price.key, regime}]
			if s != nil && (filter == "" || filter == regime) {
				rows = append(rows, s.row(journalSetupPriceRow(price.key, &s.price), journalRegimeLabels[regime]))
			}
		}
	}
	slices.SortFunc(rows, func(a, b journalSetupAnalysisRow) int {
		if ranking := journalRankR(a.netR, b.netR); ranking != 0 {
			return ranking
		}
		if tags := cmp.Compare(a.Tags, b.Tags); tags != 0 {
			return tags
		}
		return cmp.Compare(a.RegimeLabel, b.RegimeLabel)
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
		metrics.add(d, journalClosed(entry))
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
