package board

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

// The symbol detail first screen (hk 8570) holds three blocks only: what changed
// since the previous scoring run, the latest price, news and disclosure with
// source and time, and the latest stored judgement. Every line shows a value or
// the reason there is none.

const (
	// firstRunLimit bounds how far back the stored runs are searched for the
	// symbol; runs are read firstRunBatch at a time.
	firstRunLimit = 12
	firstRunBatch = 4
	// firstMissStreak stops the search once this many consecutive runs answered
	// 404: a symbol that dropped out of the stored runs is not worth the rest
	// of the bound (hk 8880).
	firstMissStreak = 2 * firstRunBatch
	// decisionDays is the widest window retro_decisions accepts.
	decisionDays = 365
	// priceAtPages bounds the minute-bar pages read to reach a cutoff.
	priceAtPages = 4
)

const (
	lineChanged = "changed"
	lineSame    = "same"
	lineValue   = "value"
	lineMissing = "missing"
	linePending = "pending"
)

const (
	noBaseline    = "비교 기준 회차 없음"
	noPreviousRun = "비교할 이전 회차 없음"
)

// firstLine is one line of a first-screen block. ID is also the out-of-band
// swap target for the lines the price and research reads fill in later.
type firstLine struct {
	ID, Name, State, Text, Source, At string
	OOB                               bool
}

type firstScreen struct {
	Basis                   string
	Changed, Now, Judgement []firstLine
	// Coin is the crypto evidence block (hk 8589): quote and order-book
	// times, the support basis, each stage and the next re-evaluation.
	Coin []firstLine
	// Plan is the selected row's own plan with the stage evidence read for it.
	Plan planView
	// RetroURL opens the symbol's retrospective view; RetroReason says why
	// there is none. RetroOpen marks the retrospective view itself.
	RetroURL, RetroReason, LatestURL string
	RetroOpen                        bool
	// since is the baseline the later price and research reads compare with.
	since time.Time
}

// symbolRun is one stored run's row for the symbol.
type symbolRun struct {
	run   autotrader.ScoringRun
	board string
	row   autotrader.ScoringRow
}

type symbolHistory struct {
	current, previous *symbolRun
	searched, failed  int
	// newerFailed counts non-404 failures of runs newer than current; only
	// possible without a pinned run. betweenFailed counts those between
	// current and previous.
	newerFailed, betweenFailed int
	listFailed                 bool
}

// symbolRowIn finds the symbol's row in run: on board with rowKind when they are
// given, else on the first board that holds the symbol.
func symbolRowIn(run autotrader.ScoringRun, symbol, board, rowKind string) *symbolRun {
	for _, name := range boards {
		if (board != "" && name != board) || !applies(run, name) {
			continue
		}
		for _, row := range run.Boards[name] {
			if row.Symbol != symbol || (rowKind != "" && effectiveRowKind(row.RowKind) != rowKind) {
				continue
			}
			return &symbolRun{run: run, board: name, row: row}
		}
	}
	return nil
}

// symbolHistory reads stored runs newest first until it knows the current row
// and the one before it. pinned is the run the page is on;
// without it the newest run holding the symbol is current.
func (s server) symbolHistory(ctx context.Context, market, symbol string, pinned *symbolRun) symbolHistory {
	history := symbolHistory{current: pinned}
	board, rowKind := "", ""
	if pinned != nil {
		board, rowKind = pinned.board, effectiveRowKind(pinned.row.RowKind)
	}
	summaries, err := s.recentRuns(ctx, market)
	if err != nil {
		history.listFailed = true
		return history
	}
	older := make([]autotrader.ScoringRunSummary, 0, len(summaries))
	for _, summary := range summaries {
		if pinned != nil && (strings.EqualFold(summary.ID, pinned.run.ID) || !summary.CutoffAt.Before(pinned.run.CutoffAt)) {
			continue
		}
		older = append(older, summary)
	}
	sort.SliceStable(older, func(i, j int) bool { return older[i].CutoffAt.After(older[j].CutoffAt) })
	if len(older) > firstRunLimit {
		older = older[:firstRunLimit]
	}
	misses := 0
	for start := 0; start < len(older); start += firstRunBatch {
		batch := older[start:min(start+firstRunBatch, len(older))]
		runs := make([]autotrader.ScoringRun, len(batch))
		errs := make([]error, len(batch))
		var wg sync.WaitGroup
		for i, summary := range batch {
			wg.Add(1)
			go func() {
				defer wg.Done()
				runs[i], errs[i] = s.symbolRows(ctx, market, summary.ID, symbol)
			}()
		}
		wg.Wait()
		for i := range batch {
			history.searched++
			if errs[i] != nil {
				// AT answers 404 for a run that does not hold the symbol.
				var call *autotrader.CallError
				if !errors.As(errs[i], &call) || call.Status != http.StatusNotFound {
					history.failed++
					switch {
					case history.current == nil:
						history.newerFailed++
					case history.previous == nil:
						history.betweenFailed++
					}
					misses = 0
				} else {
					misses++
				}
				continue
			}
			misses = 0
			hit := symbolRowIn(runs[i], symbol, board, rowKind)
			switch {
			case hit == nil:
			case history.current == nil:
				history.current = hit
				board, rowKind = hit.board, effectiveRowKind(hit.row.RowKind)
			case history.previous == nil:
				history.previous = hit
			}
		}
		if history.previous != nil || misses >= firstMissStreak {
			break
		}
	}
	return history
}

// searchedPhrase names how many stored runs the search read: the bound is not
// fixed when a miss streak stops it early or the list is shorter (hk 8894).
func (h symbolHistory) searchedPhrase() string {
	if h.searched == 0 {
		return "조회할 저장 회차가 없어 "
	}
	return fmt.Sprintf("최근 %d개 회차에 ", h.searched)
}

// missingRun says why no run was found.
func (h symbolHistory) missingRun(otherwise string) string {
	switch {
	case h.listFailed:
		return "점수 회차 목록 조회 실패"
	case h.failed > 0:
		return fmt.Sprintf("%s · 회차 %d개 조회 실패", otherwise, h.failed)
	}
	return otherwise
}

// newerFailureNote warns that a newer run read failed, so current may not be
// the newest run.
func (h symbolHistory) newerFailureNote() string {
	if h.current == nil || h.newerFailed == 0 {
		return ""
	}
	return fmt.Sprintf(" · 더 새로운 회차 %d개 조회 실패, 최신인지 미확인", h.newerFailed)
}

// betweenFailureNote warns that a run read failed between current and
// previous, so previous may not be the run right before current.
func (h symbolHistory) betweenFailureNote() string {
	if h.previous == nil || h.betweenFailed == 0 {
		return ""
	}
	return fmt.Sprintf(" · 비교 회차보다 새로운 회차 %d개 조회 실패", h.betweenFailed)
}

func runSource(hit *symbolRun) string { return "AT 점수 회차 " + shortID(hit.run.ID) }

func runCutoff(hit *symbolRun) string { return "컷오프 " + date(hit.run.CutoffAt) }

func scoreChangeLine(h symbolHistory) firstLine {
	line := firstLine{ID: "first-score-change", Name: "점수", State: lineMissing, Source: "AT 점수 회차", At: "시각 없음"}
	current := h.current
	if current == nil {
		line.Text = h.missingRun(h.searchedPhrase() + "이 종목의 저장 점수 없음")
		return line
	}
	line.Source, line.At = runSource(current), runCutoff(current)
	notes := h.newerFailureNote() + h.betweenFailureNote()
	name := label(current.board)
	if current.board == "buy" {
		name += " · " + rowKindLabel(current.row.RowKind)
	}
	now := score(current.row, current.board)
	if h.previous == nil {
		line.Text = fmt.Sprintf("%s %s · %s", name, now, h.missingRun(noPreviousRun)) + notes
		return line
	}
	previous := h.previous
	before := score(previous.row, previous.board)
	rank := func(value *int) string {
		if value == nil {
			return "미확인"
		}
		return strconv.Itoa(*value)
	}
	if before == now && rank(previous.row.Rank) == rank(current.row.Rank) {
		line.State, line.Text = lineSame, fmt.Sprintf("%s 변화 없음 · %s · 순위 %s", name, now, rank(current.row.Rank))+notes
		return line
	}
	line.State = lineChanged
	line.Text = fmt.Sprintf("%s %s → %s · 순위 %s → %s", name, before, now, rank(previous.row.Rank), rank(current.row.Rank)) + notes
	return line
}

// planAsOf is the row's plan as it stood at the run's own cutoff, so that a
// plan which has expired since is not reported as a change between two runs.
func planAsOf(hit *symbolRun, at time.Time, evidence planEvidence) planView {
	return newPlanView(hit.row, hit.run.Market, hit.board, hit.run.Session, hit.run.Venue, hit.run.ID, at, evidence)
}

func planFields(v planView) [][2]string {
	return [][2]string{
		{"구분", v.Kind}, {"상태", v.Status}, {"단계 사유", v.StageReason}, {"대기 사유", v.WatchReason}, {"발동", v.Trigger}, {"익절", v.TakeProfit},
		{"손절 발동", v.StopLeg}, {"주문가", v.OrderPrice}, {"수량", v.Quantity}, {"목표", v.Target},
		{"손절·무효", v.StopInvalidation}, {"보유 사유", v.HoldReason}, {"논지", v.Thesis},
	}
}

func planSummary(v planView) string {
	if !v.Present {
		return v.Absent
	}
	return joinText(v.Kind, v.Status, v.StageReason, v.WatchReason, v.Trigger, labelled("익절 ", v.TakeProfit), labelled("손절 ", v.StopLeg),
		v.OrderPrice, v.Quantity, labelled("목표 ", v.Target), labelled("손절·무효 ", v.StopInvalidation), v.HoldReason, labelled("논지 ", v.Thesis))
}

func planChangeLine(h symbolHistory) firstLine {
	line := firstLine{ID: "first-plan-change", Name: "계획", State: lineMissing, Source: "AT 점수 회차", At: "시각 없음"}
	current := h.current
	if current == nil {
		line.Text = h.missingRun(h.searchedPhrase() + "이 종목의 저장 계획 없음")
		return line
	}
	line.Source, line.At = runSource(current), runCutoff(current)
	notes := h.newerFailureNote() + h.betweenFailureNote()
	now := planAsOf(current, current.run.CutoffAt, planEvidence{})
	if h.previous == nil {
		line.Text = planSummary(now) + " · " + h.missingRun(noPreviousRun) + notes
		return line
	}
	previous := h.previous
	before := planAsOf(previous, previous.run.CutoffAt, planEvidence{})
	switch {
	case !before.Present && !now.Present:
		line.State, line.Text = lineSame, "두 회차 모두 "+now.Absent+notes
	case !before.Present:
		line.State, line.Text = lineChanged, "계획 새로 생성 · "+planSummary(now)+notes
	case !now.Present:
		line.State, line.Text = lineChanged, "이전 계획 없어짐 · "+now.Absent+notes
	default:
		var changes []string
		old := planFields(before)
		for i, field := range planFields(now) {
			if field[1] != old[i][1] {
				changes = append(changes, fmt.Sprintf("%s %s → %s", field[0], fallback(old[i][1], "없음"), fallback(field[1], "없음")))
			}
		}
		if len(changes) == 0 {
			line.State, line.Text = lineSame, "변화 없음 · "+planSummary(now)+notes
		} else {
			line.State, line.Text = lineChanged, strings.Join(changes, " · ")+notes
		}
	}
	return line
}

// --- news and disclosures ---

func contextPartNamed(view latestContextView, name string) (contextPartView, bool) {
	for _, part := range view.Parts {
		if part.Name == name {
			return part, true
		}
	}
	return contextPartView{}, false
}

// newestItem is the item with the latest own time; items without one come last.
func newestItem(items []contextItemView) contextItemView {
	best := items[0]
	for _, item := range items[1:] {
		if item.At.After(best.At) {
			best = item
		}
	}
	return best
}

// itemTime names an item's own time. The read's basis time is not the item's.
func itemTime(item contextItemView) string {
	switch {
	case item.At.IsZero():
		return "게시 시각 미확인 · 조회 기준 " + item.BasisTime
	case item.DateOnly:
		return item.At.In(kst).Format(time.DateOnly) + " (시각 미확인)"
	}
	return timeLabel(item.At)
}

// contextGap is the reason a part has no item to show, and its line state.
func contextGap(view latestContextView, part contextPartView) (string, string) {
	if view.ShouldRead && part.Status == "not_confirmed" {
		return "조회 중", linePending
	}
	return part.Label, lineMissing
}

func staleNote(part contextPartView) string {
	if part.Status == "stale" {
		return " · " + part.Label
	}
	return ""
}

// retroExcludes reports whether an item is left out of a retrospective line:
// received after the cutoff, or its own time is after the cutoff's KST day.
func retroExcludes(item contextItemView, cutoff time.Time) bool {
	if item.Restored {
		return true
	}
	if item.DateOnly {
		return item.At.In(kst).Format(time.DateOnly) > cutoff.In(kst).Format(time.DateOnly)
	}
	return item.At.After(cutoff)
}

// retroItems keeps only items provably received by the cutoff and reports how
// many were left out.
func retroItems(items []contextItemView, cutoff time.Time) ([]contextItemView, int) {
	if cutoff.IsZero() {
		return items, 0
	}
	kept := make([]contextItemView, 0, len(items))
	excluded := 0
	for _, item := range items {
		if retroExcludes(item, cutoff) {
			excluded++
			continue
		}
		kept = append(kept, item)
	}
	return kept, excluded
}

// retroContextPart reports whether a line filters the part's items in a
// retrospective view. A failed or unsupported part keeps today's text.
func retroContextPart(part contextPartView, cutoff time.Time) bool {
	if cutoff.IsZero() {
		return false
	}
	switch part.Status {
	case "not_confirmed", "unsupported":
		return false
	}
	return true
}

func retroExcludedNote(excluded int) string {
	if excluded == 0 {
		return ""
	}
	return fmt.Sprintf(" · 컷오프 전 수신을 확인할 수 없는 자료 %d건 제외", excluded)
}

const retroNoItem = "컷오프 전 자료 없음"

func latestItemLine(view latestContextView, id, name string, cutoff time.Time) firstLine {
	line := firstLine{ID: id, Name: name, State: lineMissing, Source: "AT latest-context", At: "시각 없음", Text: "조회 실패·미확인"}
	part, ok := contextPartNamed(view, name)
	if !ok {
		return line
	}
	line.Source = part.Source
	retro := retroContextPart(part, cutoff)
	if len(part.Items) == 0 && !retro {
		line.Text, line.State = contextGap(view, part)
		line.At = "조회 " + part.ReadAt
		return line
	}
	items, excluded := part.Items, 0
	if retro {
		items, excluded = retroItems(part.Items, cutoff)
	}
	if len(items) == 0 {
		line.State, line.Text = lineMissing, retroNoItem+retroExcludedNote(excluded)
		line.At = "조회 " + part.ReadAt
		return line
	}
	item := newestItem(items)
	line.State, line.Source, line.At = lineValue, item.Source, itemTime(item)
	line.Text = fallback(item.Summary, "제목 없음") + staleNote(part) + retroExcludedNote(excluded)
	return line
}

// newSince reports whether the item is later than since. sameDay marks a
// date-only item of since's own day, whose order cannot be known.
func newSince(item contextItemView, since time.Time) (after, sameDay bool) {
	if item.DateOnly {
		day, base := item.At.In(kst).Format(time.DateOnly), since.In(kst).Format(time.DateOnly)
		return day > base, day == base
	}
	return item.At.After(since), false
}

func itemChangeLine(view latestContextView, id, name string, since, cutoff time.Time) firstLine {
	line := firstLine{ID: id, Name: name, State: lineMissing, Source: "AT latest-context", At: "시각 없음"}
	part, ok := contextPartNamed(view, name)
	if ok {
		line.Source, line.At = part.Source, "조회 "+part.ReadAt
	}
	switch {
	case since.IsZero():
		line.Text = noBaseline
		return line
	case !ok:
		line.Text = "조회 실패·미확인"
		return line
	}
	retro := retroContextPart(part, cutoff)
	items, excluded := part.Items, 0
	if retro {
		items, excluded = retroItems(part.Items, cutoff)
		if len(items) == 0 {
			line.State, line.Text = lineMissing, retroNoItem+retroExcludedNote(excluded)
			return line
		}
	} else if len(part.Items) == 0 && part.Status != "confirmed_none" {
		line.Text, line.State = contextGap(view, part)
		return line
	}
	var fresh, today []contextItemView
	unknown := 0
	for _, item := range items {
		if item.At.IsZero() {
			unknown++
			continue
		}
		after, sameDay := newSince(item, since)
		if after {
			fresh = append(fresh, item)
		} else if sameDay {
			today = append(today, item)
		}
	}
	switch {
	case len(fresh) > 0:
		item := newestItem(fresh)
		line.State, line.Source, line.At = lineChanged, item.Source, itemTime(item)
		line.Text = fmt.Sprintf("새 %s %d건 · 최신: %s", name, len(fresh), fallback(item.Summary, "제목 없음"))
	case len(today) > 0:
		item := newestItem(today)
		line.State, line.Source, line.At = lineValue, item.Source, itemTime(item)
		line.Text = fmt.Sprintf("기준일 당일 %s %d건(전후 미확인) · %s", name, len(today), fallback(item.Summary, "제목 없음"))
	case unknown > 0:
		line.Text = fmt.Sprintf("게시 시각 미확인 %d건 · 새 자료인지 알 수 없음", unknown)
	default:
		line.State, line.Text = lineSame, fmt.Sprintf("기준 이후 새 %s 없음 · 조회 %d건", name, len(items))
	}
	line.Text += staleNote(part) + retroExcludedNote(excluded)
	return line
}

// --- price ---

// firstPrice is one price with its hk 8569 basis label. value is the raw
// number, used for the move between two prices.
type firstPrice struct {
	text, basis, source, at string
	value                   float64
	when                    time.Time
}

func rawFloat(raw []byte) (float64, bool) {
	value, err := strconv.ParseFloat(strings.Trim(string(raw), `"`), 64)
	return value, err == nil && value > 0
}

// latestPrice picks the newest quote of the latest read, else the newest bar.
func latestPrice(market string, results []latestPriceResult) (firstPrice, bool) {
	var best firstPrice
	var bestAt time.Time
	found := false
	take := func(point autotrader.LatestPricePoint, raw []byte) {
		value, ok := rawFloat(raw)
		if !ok || (found && !point.MarketTime.After(bestAt)) {
			return
		}
		found, bestAt = true, point.MarketTime
		best = firstPrice{
			text: displayRawPrice(market, raw), value: value, when: point.MarketTime,
			basis:  joinText(pointBasis(point.Session, point.MarketTime), point.Venue),
			source: "출처 " + fallback(point.Source, "미확인"), at: "시장 " + priceTime(point.MarketTime),
		}
	}
	for _, item := range results {
		if item.Result != nil && item.Result.Quote != nil {
			take(*item.Result.Quote, item.Result.Quote.Price)
		}
	}
	if found {
		return best, true
	}
	for _, item := range results {
		if item.Result == nil {
			continue
		}
		for _, bar := range item.Result.Bars {
			take(bar, bar.Close)
		}
	}
	return best, found
}

// latestPriceGap is why the latest read has no price.
func latestPriceGap(view *priceMinutes) string {
	if view.Status != "" {
		return view.Status.Label()
	}
	var reasons []string
	seen := map[string]bool{}
	for _, item := range view.Results {
		status := item.Status
		if item.Result != nil {
			status = item.Result.QuoteStatus
		}
		reason := joinText(item.Key.Venue, status.Label())
		if !seen[reason] {
			seen[reason] = true
			reasons = append(reasons, reason)
		}
	}
	return fallback(strings.Join(reasons, " / "), "가격 응답 없음")
}

func retroBarsParams(market, symbol string, cutoff time.Time) (autotrader.GetBarsParams, time.Time) {
	day := cutoff.In(kst)
	start := time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, kst)
	if market == "us" {
		local := cutoff.In(etLoc)
		start = time.Date(local.Year(), local.Month(), local.Day(), 20, 0, 0, 0, etLoc)
		if local.Before(start) {
			start = start.AddDate(0, 0, -1)
		}
	}
	barsMarket := autotrader.GetBarsParamsMarket(market)
	limit := 500
	return autotrader.GetBarsParams{
		Market: &barsMarket, Symbol: symbol, Tf: "1m", Limit: &limit,
		From: openapi_types.Date{Time: start.In(kst)}, To: openapi_types.Date{Time: day},
	}, start
}

// priceAt is the last stored minute bar whose receipt before cutoff is proven.
func (s server) priceAt(ctx context.Context, market, symbol string, cutoff time.Time) (firstPrice, string) {
	if market != "kr" && market != "us" {
		return firstPrice{}, "저장 분봉 미지원 시장"
	}
	if s.storedMinutes == nil {
		return firstPrice{}, "저장 분봉 연결 없음"
	}
	params, start := retroBarsParams(market, symbol, cutoff)
	var last autotrader.BarRow
	for page := 0; ; page++ {
		stored, err := autotrader.ReadRetrospectiveMinutes(ctx, s.storedMinutes, params, start, cutoff)
		if err != nil {
			return firstPrice{}, "저장 분봉 조회 실패"
		}
		s.markCollectionRead("board", "public."+market+"_candles_1m")
		for _, row := range stored.Data {
			if row.ClosePrice != nil && (row.Time.After(last.Time) || (row.Time.Equal(last.Time) && row.Venue != nil && *row.Venue == "KRX")) {
				last = row
			}
		}
		if stored.NextCursor == "" {
			break
		}
		if page+1 >= priceAtPages {
			return firstPrice{}, "분봉이 많아 컷오프 직전 값을 확정할 수 없음"
		}
		cursor := stored.NextCursor
		params.Cursor = &cursor
	}
	if last.ClosePrice == nil {
		return firstPrice{}, "컷오프 전 수신이 확인된 분봉 없음"
	}
	value, ok := rawFloat([]byte(*last.ClosePrice))
	if !ok {
		return firstPrice{}, "저장 분봉 가격 미확인"
	}
	venue, source := "거래소 미확인", "미확인"
	if last.Venue != nil && *last.Venue != "" {
		venue = *last.Venue
	}
	if last.Source != nil && *last.Source != "" {
		source = *last.Source
	}
	return firstPrice{
		text: displayStoredPrice(market, last.Currency, last.Venue, last.ClosePrice), value: value, when: last.Time,
		basis: joinText(storedBar(market, last).Basis(), venue), source: "출처 " + source, at: "시장 " + priceTime(last.Time),
	}, ""
}

// priceLines builds the price line and the move since the baseline run. The
// latest read fills them in after the page; the retrospective view reads the
// stored bar of its own cutoff instead.
func (s server) priceLines(ctx context.Context, market, symbol string, view *priceMinutes, cutoff, since time.Time) (firstLine, firstLine) {
	price := firstLine{ID: "first-price", Name: "가격", State: lineMissing, Source: "AT 최신 시세", At: "시각 없음"}
	move := firstLine{ID: "first-price-move", Name: "가격 변화", State: lineMissing, Source: "AT 저장 분봉", At: "시각 없음"}
	if market == "binance" {
		price.Source = binanceSourceLabel
		price.Text = "마감 종가 없음"
		move.Source, move.Text = price.Source, "가격 변화 미지원"
		if !strings.HasSuffix(symbol, "USDT") {
			price.Text = "USDT 현물 종목만 지원"
			return price, move
		}
		if s.binance != nil {
			bars, err := s.binance.ClosedUntil(ctx, symbol, "1h", nowFunc(), 1)
			if err == nil && len(bars) > 0 {
				bar := bars[len(bars)-1]
				if _, ok := exactPrice(bar.C); ok {
					price.State, price.Text, price.At = lineValue, grouped(trimDecimal(bar.C))+" USDT · 1h 마감 종가", priceTime(bar.Close)
				}
			}
		}
		return price, move
	}

	var now firstPrice
	have := false
	switch {
	case view == nil:
		price.Text = "시세 연결 없음"
	case view.Retro:
		price.Source = "AT 저장 분봉"
		found, reason := s.priceAt(ctx, market, symbol, cutoff)
		if reason != "" {
			price.Text = reason
		} else {
			now, have = found, true
		}
	case view.Pending:
		price.State, price.Text = linePending, "조회 중"
		move.State, move.Text = linePending, "조회 중"
		if !view.AutoRead {
			price.State, price.Text = lineMissing, "시세를 열어 조회"
			move.State, move.Text = lineMissing, "시세를 열어 조회"
		}
		if since.IsZero() {
			move.State, move.Text = lineMissing, noBaseline
		}
		return price, move
	default:
		if found, ok := latestPrice(market, view.Results); ok {
			now, have = found, true
		} else {
			price.Text = latestPriceGap(view)
		}
	}
	if have {
		price.State, price.Source, price.At = lineValue, now.source, now.at
		price.Text = now.text + " · " + now.basis
		if view.Retro {
			price.Text += " · 회차 컷오프 시점"
		}
	}
	switch {
	case since.IsZero():
		move.Text = noBaseline
	case view != nil && view.Retro && since.Equal(cutoff):
		move.Text = noPreviousRun
	case !have:
		move.Text = "현재 가격 없음 · " + price.Text
	case now.when.Before(since):
		// An older price must not be shown as a move after the baseline.
		move.State, move.Source, move.At = lineSame, now.source, now.at
		move.Text = "기준 " + date(since) + " 이후 새 가격 없음"
	default:
		before, reason := s.priceAt(ctx, market, symbol, since)
		if reason != "" {
			move.Text = "기준 가격 없음 · " + reason
			move.At = "기준 " + date(since)
			return price, move
		}
		move.State = lineChanged
		if before.value == now.value {
			move.State = lineSame
		}
		move.Text = fmt.Sprintf("%s · %s (%s) → %s (%s)", pct(now.value/before.value-1), before.text, before.basis, now.text, now.basis)
		if before.basis == now.basis {
			move.Text = fmt.Sprintf("%s · %s → %s · %s", pct(now.value/before.value-1), before.text, now.text, now.basis)
		}
		move.Source = before.source + " → " + now.source
		move.At = before.at + " → " + now.at
	}
	return price, move
}

// --- previous judgement ---

var (
	decisionKindText  = map[string]string{"proposal": "주문 제안", "direct_order": "직접 주문", "declined": "거절·미실행"}
	referenceKindText = map[string]string{"approval_price": "승인가", "candidate_price": "후보가", "limit": "지정가", "quote_at_decision": "판단 시점 호가"}
)

// decisionLine is the symbol's newest recorded decision of the last year.
// Switch after the AT latest_decision endpoint is deployed (hk 8639).
const useLatestDecisionSummary = false

type latestDecisionSource interface {
	LatestDecision(context.Context, *autotrader.RetroDecisionsParams) (autotrader.Result, error)
}

func (s server) decisionLine(ctx context.Context, market, symbol string, detail bool, cutoff time.Time) firstLine {
	retro := !cutoff.IsZero()
	line := firstLine{ID: "first-decision", Name: "판단 기록", State: lineMissing, Source: "AT 판단 기록", At: "시각 없음"}
	if s.orderHistory == nil {
		line.Text = "AT 판단 기록 연결 없음"
		return line
	}
	summary, hasSummary := s.orderHistory.(latestDecisionSource)
	if !detail && (!useLatestDecisionSummary || !hasSummary) {
		line.Text = "회고 상세에서 판단 기록을 조회할 수 있습니다."
		return line
	}
	decisionMarket := autotrader.RetroDecisionsParamsMarket(market)
	if market == "upbit" || market == "binance" {
		decisionMarket = "crypto"
	}
	today := nowFunc().In(kst)
	if retro {
		today = cutoff.In(kst)
	}
	end := time.Date(today.Year(), today.Month(), today.Day(), 0, 0, 0, 0, time.UTC)
	limit := 500
	params := autotrader.RetroDecisionsParams{
		Market: &decisionMarket, Symbol: &symbol, Limit: &limit,
		From: openapi_types.Date{Time: end.AddDate(0, 0, -decisionDays)}, To: openapi_types.Date{Time: end},
	}
	var latest *autotrader.DecisionRow
	for page := 0; ; page++ {
		var result orderPage[autotrader.DecisionRow]
		var err error
		if detail {
			result, err = decodeOrderPage[autotrader.DecisionRow](s.orderHistory.RetroDecisions(ctx, &params))
		} else {
			result, err = decodeOrderPage[autotrader.DecisionRow](summary.LatestDecision(ctx, &params))
		}
		if err != nil {
			line.Text = "AT 판단 기록 조회 실패"
			return line
		}
		for _, row := range result.Data {
			if row.Symbol != symbol || row.DecidedAt == nil {
				continue
			}
			if retro && row.DecidedAt.After(cutoff) {
				continue
			}
			if latest == nil || row.DecidedAt.After(*latest.DecidedAt) {
				latest = &row
			}
		}
		if !detail || result.NextCursor == nil {
			break
		}
		// The rows have no promised order, so a cut read cannot name the latest.
		if page+1 >= orderHistoryMaxPages {
			line.Text = "판단 기록이 많아 최신 항목을 확정할 수 없음"
			return line
		}
		params.Cursor = result.NextCursor
	}
	if latest == nil {
		if retro {
			line.Text = fmt.Sprintf("컷오프 이전 %d일 저장된 판단 없음", decisionDays)
		} else {
			line.Text = fmt.Sprintf("최근 %d일 저장된 판단 없음", decisionDays)
		}
		return line
	}
	side := "방향 미기록"
	if latest.Side != nil {
		switch string(*latest.Side) {
		case "buy":
			side = "매수"
		case "sell":
			side = "매도"
		}
	}
	kind := "종류 미기록"
	if latest.DecisionKind != nil {
		kind = fallback(decisionKindText[string(*latest.DecisionKind)], kind)
	}
	reference := ""
	if latest.ReferencePrice != nil && latest.ReferenceKind != nil {
		value := string(*latest.ReferencePrice)
		reference = labelled(fallback(referenceKindText[string(*latest.ReferenceKind)], "기준가")+" ", displayNumber(value, marketCurrency(market), displayPrice))
	}
	stop := ""
	if latest.StopPrice != nil {
		value := string(*latest.StopPrice)
		stop = "손절 " + displayNumber(value, marketCurrency(market), displayPrice)
	}
	line.State, line.At = lineValue, date(*latest.DecidedAt)
	line.Text = joinText(kind, side, labelled("전략 ", orderValue(latest.Strategy)), reference, stop)
	return line
}

func marketCurrency(market string) string {
	switch market {
	case "us":
		return "USD"
	case "kr", "upbit":
		return "KRW"
	}
	return "CRYPTO"
}

// storedPlanLine is the plan of the current row only: the same run, symbol and
// row kind. A plan of another row, board or run is never shown here (hk 8589).
func storedPlanLine(h symbolHistory, view planView) firstLine {
	line := firstLine{ID: "first-plan", Name: "저장 계획", State: lineMissing, Source: "AT 점수 회차", At: "시각 없음"}
	current := h.current
	if current == nil {
		line.Text = h.missingRun(h.searchedPhrase() + "이 종목의 저장 계획 없음")
		return line
	}
	line.Source, line.At = runSource(current), runCutoff(current)
	note := h.newerFailureNote()
	if !view.Present {
		line.Text = view.Absent + note
		return line
	}
	line.State, line.Text = lineValue, planSummary(view)+note
	line.Source += " · " + view.Identity + " · " + view.Scope + " · " + view.Operation
	line.At = joinText(runCutoff(current), view.Expiry)
	return line
}

// --- assembly ---

// firstScreenFor builds the three blocks. pinned is the run row the page shows,
// nil on the latest view. retroView applies only with a pinned run.
func (s server) firstScreenFor(ctx context.Context, market, symbol string, pinned *symbolRun, research latestContextView, prices *priceMinutes, detail, retroView bool) firstScreen {
	retro := retroView && pinned != nil
	var history symbolHistory
	var cutoff time.Time
	if pinned != nil {
		cutoff = pinned.run.CutoffAt
	}
	var retroCutoff time.Time
	if retro {
		retroCutoff = cutoff
	}
	var decision firstLine
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		decision = s.decisionLine(ctx, market, symbol, detail, retroCutoff)
	}()
	history = s.symbolHistory(ctx, market, symbol, pinned)
	wg.Wait()

	view := firstScreen{}
	baseline := history.previous
	if baseline == nil {
		baseline = history.current
	}
	switch {
	case baseline == nil:
		view.Basis = history.missingRun("비교 기준 없음 · " + history.searchedPhrase() + "이 종목의 저장 회차 없음")
	default:
		view.since = baseline.run.CutoffAt
		view.Basis = fmt.Sprintf("비교 기준 · 회차 %s · %s", shortID(baseline.run.ID), runCutoff(baseline))
		if history.previous == nil {
			view.Basis += " · " + history.missingRun("이전 회차가 없어 이 회차 기준")
		}
		view.Basis += history.newerFailureNote() + history.betweenFailureNote()
	}
	price, move := s.priceLines(ctx, market, symbol, prices, cutoff, view.since)
	view.Changed = []firstLine{
		scoreChangeLine(history),
		planChangeLine(history),
		itemChangeLine(research, "first-news-change", "뉴스", view.since, retroCutoff),
		itemChangeLine(research, "first-disclosure-change", "공시", view.since, retroCutoff),
		move,
	}
	view.Now = []firstLine{
		price,
		latestItemLine(research, "first-news", "뉴스", retroCutoff),
		latestItemLine(research, "first-disclosure", "공시", retroCutoff),
	}
	own, ownPlan := s.rowPlan(ctx, market, history.current, detail, retro)
	view.Plan = own
	view.Judgement = []firstLine{decision, storedPlanLine(history, own)}
	if market == "upbit" {
		view.Coin = s.coinEvidence(history.current, ownPlan, own)
	}

	current := history.current
	switch {
	case market != "kr" && market != "us":
		view.RetroReason = "회고 보기 미지원 시장"
	case current == nil:
		view.RetroReason = history.missingRun(history.searchedPhrase() + "이 종목의 저장 회차 없음")
	case s.storedMinutes == nil:
		view.RetroReason = "저장 분봉 연결 없음"
	default:
		selected := selection{Market: market, RunID: current.run.ID, Board: current.board, RowKind: effectiveRowKind(current.row.RowKind)}
		view.LatestURL = selected.url("/symbol", symbol)
		view.RetroURL = view.LatestURL + "&price_mode=retro#symbol-prices"
		view.RetroOpen = prices != nil && prices.Retro
	}
	return view
}

// rowPlan is the current row's own plan with the stage evidence read for it.
// In a retrospective view it is judged at the pinned run's cutoff and reads no
// order or strategy evidence.
func (s server) rowPlan(ctx context.Context, market string, current *symbolRun, detail, retro bool) (planView, *autotrader.DerivedLevelPlan) {
	if current == nil {
		return planView{}, nil
	}
	plan, _ := attachPlan(current.row, current.board, current.run.ID)
	at := nowFunc()
	evidence := planEvidence{OrdersReason: "회고 상세에서 조회", StrategyReason: "회고 상세에서 조회"}
	switch {
	case retro:
		at = current.run.CutoffAt
		evidence = planEvidence{OrdersReason: "회고 보기에서는 현재 상태를 쓰지 않음", StrategyReason: "회고 보기에서는 현재 상태를 쓰지 않음"}
	case detail:
		evidence = s.planEvidenceFor(ctx, market, plan)
	}
	return planAsOf(current, at, evidence), plan
}

// withSince carries the first screen's baseline to a later fragment read.
func withSince(target string, since time.Time) string {
	if since.IsZero() {
		return target
	}
	return target + "&since=" + url.QueryEscape(since.UTC().Format(time.RFC3339Nano))
}

func parseSince(query url.Values) time.Time {
	since, _ := time.Parse(time.RFC3339Nano, query.Get("since"))
	return since
}

func outOfBand(lines ...firstLine) []firstLine {
	for i := range lines {
		lines[i].OOB = true
	}
	return lines
}

type priceFragment struct {
	Prices *priceMinutes
	Lines  []firstLine
}

// renderPrices answers the latest price read with the section and the first
// screen's price lines, so one read fills both.
func (s server) renderPrices(w http.ResponseWriter, r *http.Request, view *priceMinutes, symbol string, since time.Time) {
	view.ReadURL = withSince(view.ReadURL, since)
	price, move := s.priceLines(r.Context(), view.Market, symbol, view, time.Time{}, since)
	s.render(w, r, "price-fragment", priceFragment{view, outOfBand(price, move)}, http.StatusOK)
}

type contextFragment struct {
	Context latestContextView
	Lines   []firstLine
}

func (s server) renderContext(w http.ResponseWriter, r *http.Request, view latestContextView, since, cutoff time.Time) {
	view.ReadURL, view.RefreshURL = withSince(view.ReadURL, since), withSince(view.RefreshURL, since)
	s.render(w, r, "context-fragment", contextFragment{view, outOfBand(
		itemChangeLine(view, "first-news-change", "뉴스", since, cutoff),
		itemChangeLine(view, "first-disclosure-change", "공시", since, cutoff),
		latestItemLine(view, "first-news", "뉴스", cutoff),
		latestItemLine(view, "first-disclosure", "공시", cutoff),
	)}, http.StatusOK)
}
