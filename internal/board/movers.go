package board

import (
	"context"
	"fmt"
	"github.com/mgh3326/factortrail/internal/observe"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Coverage states describe exceptions to a fresh stored minute.
const (
	CoverageNotCollected = "not_collected"
	CoverageNotTarget    = "not_target"
	CoverageDelayed      = "delayed"
	CoverageFetchFailed  = "fetch_failed"
)

const (
	// moverRunInterval is the cadence of the AT minute-collection runs.
	moverRunInterval = 5 * time.Minute

	// moverBasisLag is how far the newest stored minute may trail the clock
	// during an active session. Bars arrive in batches about every
	// moverRunInterval and were seen up to 11 minutes after their minute
	// (hk 8603), so three intervals separates a normal batch from a stall.
	moverBasisLag = 3 * moverRunInterval
	// minUsualSessions is the fewest prior sessions a same-time-of-day median
	// may be computed from.
	minUsualSessions = 3
	// usualSessionLimit is how many of the newest prior sessions feed the median.
	usualSessionLimit = 10
	moverRowLimit     = 30
	// barLookback is how far before the wanted minute a bar may sit and still
	// stand in for it when computing the 5/15 minute moves.
	barLookback = 2 * time.Minute
)

// MoverCapture is the first time a symbol appeared in the stored mover
// snapshots for the trading date.
type MoverCapture struct {
	Symbol, Name string
	CapturedAt   time.Time
	// SourceReceivedAt is AT's own first_received_at for the mover row. It is
	// absent until AT records it (hk 8203) and shown only when present.
	SourceReceivedAt *time.Time
}

// ListedSymbol is a symbol that a ranking source listed for the trading date.
// Source names the ranking that put it on the list.
type ListedSymbol struct{ Symbol, Name, Source string }

// MoverBar is one stored KR minute bar with its retrieval time.
type MoverBar struct {
	At, ReceivedAt time.Time
	Venue, Segment string
	Open, Close    float64
	Value          *float64
}

// PrevClose is the previous KRX session's daily value. Source decides what it
// may be called: only the official daily row is a regular-session close.
type PrevClose struct {
	Close  float64
	Date   string
	Source string
	// StoredDaily is the stored daily candle's value for the same session when
	// Close is the official one; nil when there is none to compare with.
	StoredDaily *float64
}

// SessionValue is one prior session's cumulative traded value up to the same
// time of day as today's cutoff.
type SessionValue struct {
	Date  string
	Value float64
}

// SymbolSector is a symbol's sector. ID is empty when the symbol has none.
type SymbolSector struct{ ID, Name string }

// MoverData is everything the mover section reads, already grouped by symbol.
type MoverData struct {
	// Date is the KST trading date (2006-01-02).
	Date     string
	Captures []MoverCapture
	// HiddenCaptures counts captured symbols the reader left out for size.
	HiddenCaptures int
	Listed         []ListedSymbol
	Names          map[string]string
	// Bars are today's minute bars per symbol; a listed symbol with any bar is
	// present (possibly with no more than the existence of a row).
	Bars      map[string][]MoverBar
	PrevClose map[string]PrevClose
	// UsualCutoff is the instant today's cumulative value is measured up to;
	// Usual holds each symbol's prior sessions cut at the same time of day.
	UsualCutoff time.Time
	Usual       map[string][]SessionValue
	Sectors     map[string]SymbolSector
	// Stale marks inputs that failed in this read but reuse the previous
	// successful read's values (same trading date only). The time is the
	// previous fetch that the kept values were read in: the 갱신 실패 basis.
	// A failed input with no entry here never had a good read, so the board
	// shows 미수집 for it.
	Stale map[string]time.Time
	// Gaps maps an input name to why it could not be read.
	Gaps map[string]string
	// ReadAt is when the board read these inputs from storage. A cached
	// snapshot keeps its own read time; it is zero for an unread value.
	ReadAt time.Time
	// ReadFailed marks a failed refresh that kept the last good snapshot.
	ReadFailed bool
}

// MoverSource reads the stored inputs of the movers section with the board's
// read-only role. It never writes.
type MoverSource interface {
	ReadMovers(ctx context.Context, now time.Time) (MoverData, error)
}

// Option customises the board handler.
type Option func(*server)

// WithMovers enables the "today's movers" section and the symbol timeline's
// first-capture entry.
func WithMovers(source MoverSource) Option {
	return func(s *server) {
		s.movers = source
		if s.moverSnapshot == nil {
			s.moverSnapshot = &moverSnapshot{}
		}
	}
}

// metric is a displayable number or the reason there is none. It is never a
// silent zero.
type metric struct {
	Text, Reason string
}

type moverRow struct {
	Symbol, Name     string
	Venue, Session   string
	State, StateText string
	ListedSource     string
	Last             metric
	ChangePrevClose  metric
	ChangeOpen       metric
	Move5, Move15    metric
	ValueUsual       metric
	Sector           metric
	CapturedAt       string
	FirstReceipt     string
	ReceiptDelay     string
	SourceReceivedAt string
	CurrentLag       string
	MinuteBar        string
	MinuteReceivedAt string
	// MinuteBasis is the trading day, session and source of MinuteBar's price.
	MinuteBasis string
	// PrevCloseDiff marks a stored daily value that differs from the official
	// close of the same session.
	PrevCloseDiff string
	LiveTrade     *moverTrade
	sortChange    *float64 // change vs previous close; nil when unavailable
	sectorID      string
}

type moverSection struct {
	Date        string
	ViewSession string
	Market      string
	Rows        []moverRow
	Hidden      int
	Reason      string
	Gap         []string
	Defined     bool
	// Refresh is the fragment poll interval in seconds; always positive.
	Refresh int
	// RefreshText names the polling case in the movers header.
	RefreshText string
	// StoredMinuteAt is the newest stored minute bar behind the rows, KST
	// HH:MM:SS. Empty when no bar is stored.
	StoredMinuteAt string
	// Freshness separates three times (hk 8603): ReadAt, when the board read
	// the stored inputs; Basis, the newest stored minute bar's minute; Receipt,
	// when AT's collector received the newest stored bar. Reason says why a
	// value is stale, and tells a collection delay from an old board read.
	Freshness freshnessView
	// FillwireTradeAt is the newest Fillwire trade overlaid on the rows, KST
	// HH:MM:SS. Empty when no fresh trade is overlaid.
	FillwireTradeAt string
}

var coverageText = map[string]string{
	"":                   "수집됨",
	CoverageNotCollected: "미수집",
	CoverageNotTarget:    "수집 대상 아님",
	CoverageDelayed:      "분봉 지연",
	CoverageFetchFailed:  "조회 실패",
}

func pct(v float64) string { return fmt.Sprintf("%+.2f%%", v*100) }

func hms(t time.Time) string { return t.In(kst).Format("15:04:05") }

func lagText(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	d = d.Round(time.Second)
	if d < time.Minute {
		return fmt.Sprintf("%d초", int(d.Seconds()))
	}
	return fmt.Sprintf("%d분 %02d초", int(d.Minutes()), int(d.Seconds())%60)
}

func krMinuteOfDay(t time.Time) time.Duration {
	k := t.In(kst)
	return time.Duration(k.Hour())*time.Hour + time.Duration(k.Minute())*time.Minute
}

const krxOpen = 9 * time.Hour

// tossInvestorRankings and tossSectorRankings are the Gaps keys whose values
// share the Listed list. Each keeps only its own source's entries.
const tossInvestorRankings = "토스 투자자 순위"

const tossSectorRankings = "토스 섹터 상승 순위"

// mergeMoverGaps reuses the previous snapshot's inputs for the sources that
// failed in next (same trading date only). Values copy forward on every
// consecutive failure; the 갱신 실패 basis is the first failure's fetch,
// carried in prev.Stale, and only a fresh failure (prev read the source)
// stamps prevFetch. A failed input the previous fetch did not read stays
// absent so the board shows 미수집. It is pure: the same two snapshots give
// the same merged data.
func mergeMoverGaps(prev MoverData, prevFetch time.Time, next MoverData) MoverData {
	// basis carries the 갱신 실패 basis for a reused input: the previous
	// Stale basis when already stale, else the previous fetch when the
	// previous read produced the input. Nothing is marked when neither did.
	// Callers invoke it only when they carried values forward for the key,
	// so an input with no kept values stays 미수집.
	basis := func(key string) {
		if b, ok := prev.Stale[key]; ok && !b.IsZero() {
			if next.Stale == nil {
				next.Stale = map[string]time.Time{}
			}
			next.Stale[key] = b
			return
		}
		if _, ok := prev.Gaps[key]; ok {
			return
		}
		if next.Stale == nil {
			next.Stale = map[string]time.Time{}
		}
		next.Stale[key] = prevFetch
	}
	keepListings := func(key string) {
		carried := false
		seen := map[string]bool{}
		for _, l := range next.Listed {
			seen[l.Symbol] = true
		}
		for _, l := range prev.Listed {
			if l.Source != key || seen[l.Symbol] {
				continue
			}
			seen[l.Symbol] = true
			next.Listed = append(next.Listed, l)
			carried = true
		}
		if carried {
			basis(key)
		}
	}
	// heldMinuteBars reports whether prev holds captured minute bars (real,
	// non-zero-At bars; existence markers are all-zero-At and belong to the
	// other key). Real bars only come from the captured-symbols query.
	heldMinuteBars := func() bool {
		for _, bars := range prev.Bars {
			for _, b := range bars {
				if !b.At.IsZero() {
					return true
				}
			}
		}
		return false
	}
	// heldMarkers reports whether prev holds existence markers for listed
	// symbols (all-zero-At entries written when only the existence query
	// succeeded).
	heldMarkers := func() bool {
		for _, bars := range prev.Bars {
			if len(bars) == 0 {
				continue
			}
			marker := true
			for _, b := range bars {
				if !b.At.IsZero() {
					marker = false
					break
				}
			}
			if marker {
				return true
			}
		}
		return false
	}
	// copyBars fills the missing symbols once for both bar keys: they share
	// one map, so per-key copies would let insertion order decide the
	// second key's label.
	copyBars := func() {
		if next.Bars == nil {
			next.Bars = map[string][]MoverBar{}
		}
		for symbol, bars := range prev.Bars {
			if _, ok := next.Bars[symbol]; !ok {
				next.Bars[symbol] = bars
			}
		}
	}
	keepCloses := func() {
		carried := false
		if next.PrevClose == nil {
			next.PrevClose = map[string]PrevClose{}
		}
		for symbol, pc := range prev.PrevClose {
			if _, ok := next.PrevClose[symbol]; !ok {
				next.PrevClose[symbol] = pc
				carried = true
			}
		}
		if carried {
			basis("전일 종가")
		}
	}
	keepSectors := func() {
		carried := false
		if next.Names == nil {
			next.Names = map[string]string{}
		}
		for symbol, name := range prev.Names {
			if _, ok := next.Names[symbol]; !ok {
				next.Names[symbol] = name
				carried = true
			}
		}
		if next.Sectors == nil {
			next.Sectors = map[string]SymbolSector{}
		}
		for symbol, sector := range prev.Sectors {
			if _, ok := next.Sectors[symbol]; !ok {
				next.Sectors[symbol] = sector
				carried = true
			}
		}
		if carried {
			basis("섹터")
		}
	}
	if _, failed := next.Gaps[tossInvestorRankings]; failed {
		keepListings(tossInvestorRankings)
	}
	if _, failed := next.Gaps[tossSectorRankings]; failed {
		keepListings(tossSectorRankings)
	}
	_, barsFailed := next.Gaps["분봉"]
	_, existenceFailed := next.Gaps["분봉 존재 여부"]
	if barsFailed || existenceFailed {
		copyBars()
		if barsFailed && heldMinuteBars() {
			basis("분봉")
		}
		if existenceFailed && heldMarkers() {
			basis("분봉 존재 여부")
		}
	}
	if _, failed := next.Gaps["전일 종가"]; failed {
		keepCloses()
	}
	if _, failed := next.Gaps["동시각 거래대금"]; failed {
		if len(next.Usual) == 0 && len(prev.Usual) > 0 {
			next.Usual, next.UsualCutoff = prev.Usual, prev.UsualCutoff
			basis("동시각 거래대금")
		}
	}
	if _, failed := next.Gaps["섹터"]; failed {
		keepSectors()
	}
	return next
}

// buildMovers assembles the section from stored inputs. It is pure: the same
// data and clock give the same rows.
func buildMovers(d MoverData, now time.Time) moverSection {
	section := moverSection{Date: d.Date, ViewSession: currentSessionAt("kr", now), Defined: true, Hidden: d.HiddenCaptures,
		Refresh: moverRefreshSeconds(now), RefreshText: moverRefreshText(now)}
	for key, reason := range d.Gaps {
		if basis, ok := d.Stale[key]; ok && !basis.IsZero() {
			section.Gap = append(section.Gap, key+" 갱신 실패 (마지막 성공 "+hms(basis)+") · "+reason)
			continue
		}
		section.Gap = append(section.Gap, key+" 미수집 · "+reason)
	}
	sort.Strings(section.Gap)
	var latest time.Time
	for _, bars := range d.Bars {
		for _, b := range bars {
			if b.At.IsZero() || !b.At.After(latest) {
				continue
			}
			latest = b.At
		}
	}
	var received time.Time
	for _, bars := range d.Bars {
		for _, b := range bars {
			if !b.At.IsZero() && b.ReceivedAt.After(received) {
				received = b.ReceivedAt
			}
		}
	}
	if !latest.IsZero() {
		section.StoredMinuteAt = hms(latest)
	}
	section.Freshness = moverFreshness(d, now, latest, received)

	captured := map[string]bool{}
	var rows []moverRow
	for _, c := range d.Captures {
		captured[c.Symbol] = true
		rows = append(rows, buildMoverRow(d, c, now))
	}
	seen := map[string]bool{}
	for _, l := range d.Listed {
		_, failed := d.Gaps["분봉 존재 여부"]
		if captured[l.Symbol] || seen[l.Symbol] || len(d.Bars[l.Symbol]) > 0 {
			// A listed symbol that already has minute rows is collected; it is
			// not a gap and not evidence of a move, so it stays off the list.
			continue
		}
		seen[l.Symbol] = true
		name := l.Name
		if name == "" {
			name = d.Names[l.Symbol]
		}
		state := CoverageNotTarget
		reason := missingMinuteReason(d, now, "분봉 존재 여부")
		if failed || d.ReadFailed {
			state = CoverageFetchFailed
		}
		rows = append(rows, moverRow{
			Symbol: l.Symbol, Name: name, State: state, StateText: coverageText[state],
			ListedSource: l.Source, Venue: "-", Session: "-",
			Last: metric{Reason: reason}, ChangePrevClose: metric{Reason: reason}, ChangeOpen: metric{Reason: reason},
			Move5: metric{Reason: reason}, Move15: metric{Reason: reason}, ValueUsual: metric{Reason: reason},
			Sector: metric{Reason: "움직임 기록 없음"},
		})
	}
	fillSectorPeers(d, rows)
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if (a.sortChange != nil) != (b.sortChange != nil) {
			return a.sortChange != nil
		}
		if a.sortChange != nil {
			return math.Abs(*a.sortChange) > math.Abs(*b.sortChange)
		}
		if (a.ListedSource == "") != (b.ListedSource == "") {
			return a.ListedSource == ""
		}
		return a.Symbol < b.Symbol
	})
	if len(rows) > moverRowLimit {
		section.Hidden += len(rows) - moverRowLimit
		rows = rows[:moverRowLimit]
	}
	section.Rows = rows
	if len(rows) == 0 {
		section.Reason = "오늘 저장된 움직임 포착 기록이 없습니다."
	}
	return section
}

func buildMoverRow(d MoverData, c MoverCapture, now time.Time) moverRow {
	name := c.Name
	if name == "" {
		name = d.Names[c.Symbol]
	}
	row := moverRow{Symbol: c.Symbol, Name: name, CapturedAt: hms(c.CapturedAt), Venue: "-", Session: "-"}
	if c.SourceReceivedAt != nil {
		row.SourceReceivedAt = hms(*c.SourceReceivedAt)
	}
	sector := d.Sectors[c.Symbol]
	row.sectorID = sector.ID
	bars := d.Bars[c.Symbol]
	_, failed := d.Gaps["분봉"]
	if len(bars) == 0 || bars[0].At.IsZero() {
		reason := missingMinuteReason(d, c.CapturedAt, "분봉")
		row.State = CoverageNotCollected
		if failed || d.ReadFailed {
			row.State = CoverageFetchFailed
		}
		row.StateText = coverageText[row.State]
		row.Last, row.ChangePrevClose, row.ChangeOpen = metric{Reason: reason}, metric{Reason: reason}, metric{Reason: reason}
		row.Move5, row.Move15 = metric{Reason: reason}, metric{Reason: reason}
		row.ValueUsual = metric{Reason: "오늘 KRX 분봉 비교 불가 · " + reason}
		row.FirstReceipt, row.ReceiptDelay = "없음", "-"
		row.Sector = sectorBase(sector, d.Gaps)
		return row
	}

	// Keep the receipt of the first bar at or after the capture minute.
	captureMinute := c.CapturedAt.Truncate(time.Minute)
	var first *MoverBar
	for i := range bars {
		b := bars[i]
		if b.At.Before(captureMinute) {
			continue
		}
		if first == nil || b.At.Before(first.At) || (b.At.Equal(first.At) && b.ReceivedAt.Before(first.ReceivedAt)) {
			first = &bars[i]
		}
	}
	if first == nil {
		row.FirstReceipt, row.ReceiptDelay = "없음", "-"
	} else if !first.ReceivedAt.IsZero() {
		row.FirstReceipt = hms(first.ReceivedAt)
		row.ReceiptDelay = lagText(first.ReceivedAt.Sub(c.CapturedAt))
	}

	fillPrices(&row, d, c.Symbol, bars, now)
	if failed || d.ReadFailed {
		row.State = CoverageFetchFailed
	}
	row.StateText = coverageText[row.State]
	row.Sector = sectorBase(sector, d.Gaps)
	return row
}

func missingMinuteReason(data MoverData, at time.Time, query string) string {
	if _, failed := data.Gaps[query]; failed || data.ReadFailed {
		return "조회 실패"
	}
	if at.IsZero() {
		at = nowFunc()
	}
	if currentSessionAt("kr", at) == "미확인" {
		return "세션 밖"
	}
	return "미수집"
}

// fillPrices derives venue, the two reference changes, the 5/15 minute moves,
// value versus usual and the current lag from one venue's bars.
func fillPrices(row *moverRow, d MoverData, symbol string, bars []MoverBar, now time.Time) {
	var last *MoverBar
	for i := range bars {
		if last == nil || newerMoverBar(bars[i], *last) {
			last = &bars[i]
		}
	}
	row.Venue = last.Venue
	row.Session = moverBarSession(*last)
	metricSession := moverMetricSession(*last)
	var same []MoverBar
	for _, b := range bars {
		if b.Venue == last.Venue && moverMetricSession(b) == metricSession {
			same = append(same, b)
		}
	}
	sort.Slice(same, func(i, j int) bool { return same[i].At.Before(same[j].At) })
	row.Last = metric{Text: displayNumber(strconv.FormatFloat(last.Close, 'f', -1, 64), "KRW", displayPrice)}
	row.MinuteBar = minuteBarSummary(same)
	row.MinuteBasis = minuteBarBasis(*last)
	if !last.ReceivedAt.IsZero() {
		row.MinuteReceivedAt = hms(last.ReceivedAt)
	}

	if pc, ok := d.PrevClose[symbol]; ok && pc.Close > 0 {
		v := last.Close/pc.Close - 1
		reason := "기준 " + dailyPriceText("kr", pc.Date, strconv.FormatFloat(pc.Close, 'f', -1, 64), pc.Source)
		row.ChangePrevClose = metric{Text: pct(v), Reason: reason}
		row.PrevCloseDiff = prevCloseDiff(pc)
		row.sortChange = &v
	} else if _, failed := d.Gaps["전일 종가"]; failed {
		row.ChangePrevClose = metric{Reason: "조회 실패"}
	} else {
		row.ChangePrevClose = metric{Reason: "기준 미확인"}
	}

	openBar := same[0]
	if last.Venue == "KRX" {
		openBar = MoverBar{}
		for _, b := range same {
			if krMinuteOfDay(b.At) == krxOpen {
				openBar = b
				break
			}
		}
	}
	if openBar.Open > 0 {
		row.ChangeOpen = metric{Text: pct(last.Close/openBar.Open - 1), Reason: row.Venue + " " + hms(openBar.At)[:5] + " 시가 " + displayNumber(strconv.FormatFloat(openBar.Open, 'f', -1, 64), "KRW", displayPrice) + " · " + minuteBarBasis(openBar)}
	} else {
		row.ChangeOpen = metric{Reason: "세션 시가 분봉 없음"}
	}

	row.Move5 = windowMove(same, *last, 5*time.Minute)
	row.Move15 = windowMove(same, *last, 15*time.Minute)
	row.ValueUsual = valueVsUsual(d, symbol, bars)

	if age, ended, known := moverBarLag(now, *last, metricSession); known {
		switch {
		case !ended:
			row.CurrentLag = lagText(age)
		case age <= moverBasisLag:
			row.CurrentLag = "세션 종료"
		default:
			row.CurrentLag = "세션 종료 때 " + lagText(age)
		}
		if age > moverBasisLag {
			row.State = CoverageDelayed
		}
	}
}

// moverBarLag measures the gap through the end of the session observed for
// this symbol and venue and whether that end has passed. A later session
// requires evidence of its own.
func moverBarLag(now time.Time, bar MoverBar, session string) (time.Duration, bool, bool) {
	var end time.Duration
	switch session {
	case priceSessionName("KRX_REGULAR"):
		end = 15*time.Hour + 30*time.Minute
	case priceSessionName("NXT_OVERLAP"):
		end = 15*time.Hour + 20*time.Minute
	case priceSessionName("NXT_PRE"):
		end = 8*time.Hour + 50*time.Minute
	case priceSessionName("KRX_AFTER"), priceSessionName("NXT_POST"):
		end = 20 * time.Hour
	default:
		return 0, false, false
	}
	local := bar.At.In(kst)
	midnight := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, kst)
	cutoff := midnight.Add(end)
	ended := !now.Before(cutoff)
	if !ended {
		cutoff = now
	}
	return cutoff.Sub(bar.At.Add(time.Minute)), ended, true
}

func moverMetricSession(bar MoverBar) string {
	// The stored segment can be UNKNOWN for the KRX closing auction minute
	// and for NTX minutes from 15:40 on. Their comparison bases still belong
	// to those sessions.
	if bar.Segment == "UNKNOWN" {
		minute := krMinuteOfDay(bar.At)
		if bar.Venue == "KRX" && minute == 15*time.Hour+30*time.Minute {
			return priceSessionName("KRX_REGULAR")
		}
		if bar.Venue == "NTX" && minute >= 15*time.Hour+40*time.Minute && minute < 20*time.Hour {
			return priceSessionName("NXT_POST")
		}
	}
	return moverBarSession(bar)
}

func newerMoverBar(a, b MoverBar) bool {
	if !a.At.Equal(b.At) {
		return a.At.After(b.At)
	}
	// Prefer NXT during its pre/post windows, and KRX during its regular
	// session. Receipt order never breaks a tie between venues.
	if a.Venue != b.Venue {
		want := "KRX"
		session := currentSessionAt("kr", a.At)
		if session == "NXT 프리" || session == "NXT 애프터" {
			want = "NTX"
		}
		if a.Venue == want || b.Venue == want {
			return a.Venue == want
		}
		return a.Venue < b.Venue
	}
	return a.ReceivedAt.Before(b.ReceivedAt)
}

func moverBarSession(bar MoverBar) string {
	if bar.Segment != "" {
		return priceSessionName(bar.Segment)
	}
	return minuteSessionName("kr", bar.Venue, bar.At)
}

// minuteBarBasis is the trading day, venue, session and source of a stored minute bar.
func minuteBarBasis(bar MoverBar) string {
	return priceBasisText(tradingDay("kr", bar.At), bar.Venue+" · "+moverBarSession(bar), sourceKRStoredMinute)
}

// prevCloseDiff names the stored daily value of the session when it differs
// from the official close the row is computed from.
func prevCloseDiff(pc PrevClose) string {
	if pc.Source != sourceKRXOfficialDaily || pc.StoredDaily == nil || *pc.StoredDaily == pc.Close {
		return ""
	}
	gap := displayNumber(strconv.FormatFloat(*pc.StoredDaily-pc.Close, 'f', -1, 64), "KRW", displayPrice)
	if *pc.StoredDaily > pc.Close {
		gap = "+" + gap
	}
	return "불일치: " + dailyPriceText("kr", pc.Date, strconv.FormatFloat(*pc.StoredDaily, 'f', -1, 64), sourceKRStoredDaily) + " · 공식 대비 " + gap
}

func minuteBarSummary(bars []MoverBar) string {
	if len(bars) == 0 {
		return ""
	}
	blocks := []rune("▁▂▃▄▅▆▇█")
	start := len(bars) - 8
	if start < 0 {
		start = 0
	}
	window := bars[start:]
	min, max := window[0].Close, window[0].Close
	for _, bar := range window[1:] {
		if bar.Close < min {
			min = bar.Close
		}
		if bar.Close > max {
			max = bar.Close
		}
	}
	var spark strings.Builder
	for _, bar := range window {
		level := 3
		if max > min {
			level = int((bar.Close-min)/(max-min)*7 + 0.5)
		}
		spark.WriteRune(blocks[level])
	}
	last := window[len(window)-1]
	return spark.String() + " · " + hms(last.At)[:5] + " " + displayNumber(strconv.FormatFloat(last.Close, 'f', -1, 64), "KRW", displayPrice)
}

func windowMove(bars []MoverBar, last MoverBar, window time.Duration) metric {
	target := last.At.Add(-window)
	var base *MoverBar
	for i := range bars {
		if !bars[i].At.After(target) {
			base = &bars[i]
		}
	}
	if base == nil || target.Sub(base.At) > barLookback || base.Close <= 0 {
		return metric{Reason: fmt.Sprintf("%d분 전 분봉 없음", int(window.Minutes()))}
	}
	return metric{Text: pct(last.Close/base.Close - 1)}
}

// valueVsUsual compares today's cumulative KRX value with the median of prior
// sessions' cumulative value at the same time of day.
func valueVsUsual(d MoverData, symbol string, bars []MoverBar) metric {
	if _, failed := d.Gaps["분봉"]; failed || d.ReadFailed {
		return metric{Reason: "오늘 KRX 분봉 조회 실패"}
	}
	if d.UsualCutoff.IsZero() || krMinuteOfDay(d.UsualCutoff) <= krxOpen {
		return metric{Reason: "정규장 시작 전이라 비교 불가"}
	}
	if reason, failed := d.Gaps["동시각 거래대금"]; failed {
		return metric{Reason: reason}
	}
	var today float64
	hasOpen := false
	for _, b := range bars {
		minute := krMinuteOfDay(b.At)
		if b.Venue != "KRX" || minute < krxOpen || minute >= krMinuteOfDay(d.UsualCutoff) {
			continue
		}
		if b.Value == nil {
			return metric{Reason: "오늘 KRX 분봉 거래대금 일부 없음"}
		}
		hasOpen = hasOpen || minute == krxOpen
		today += *b.Value
	}
	if !hasOpen {
		return metric{Reason: "오늘 KRX 정규장 시작 분봉 없음"}
	}
	prior := append([]SessionValue(nil), d.Usual[symbol]...)
	sort.Slice(prior, func(i, j int) bool { return prior[i].Date > prior[j].Date })
	if len(prior) > usualSessionLimit {
		prior = prior[:usualSessionLimit]
	}
	if len(prior) < minUsualSessions {
		return metric{Reason: fmt.Sprintf("비교할 이전 장 %d개 (최소 %d개 필요)", len(prior), minUsualSessions)}
	}
	values := make([]float64, 0, len(prior))
	for _, p := range prior {
		values = append(values, p.Value)
	}
	sort.Float64s(values)
	median := values[len(values)/2]
	if len(values)%2 == 0 {
		median = (values[len(values)/2-1] + values[len(values)/2]) / 2
	}
	if median <= 0 {
		return metric{Reason: "이전 장 같은 시각 거래대금 0"}
	}
	return metric{
		Text:   fmt.Sprintf("%.1f배", today/median),
		Reason: fmt.Sprintf("이전 %d개 장 같은 시각 중앙값 대비 · 누적 %.0f억 / %.0f억", len(values), today/1e8, median/1e8),
	}
}

func sectorBase(s SymbolSector, gaps map[string]string) metric {
	if reason, ok := gaps["섹터"]; ok {
		return metric{Reason: reason}
	}
	if s.ID == "" {
		return metric{Reason: "섹터 미분류"}
	}
	return metric{Text: s.Name}
}

// fillSectorPeers adds, per row, how many other mover rows share its sector
// and their average change against the previous close.
func fillSectorPeers(d MoverData, rows []moverRow) {
	type agg struct {
		n   int
		sum float64
	}
	bySector := map[string][]int{}
	for i, r := range rows {
		if r.sectorID != "" && r.sortChange != nil {
			bySector[r.sectorID] = append(bySector[r.sectorID], i)
		}
	}
	for i := range rows {
		r := &rows[i]
		if r.sectorID == "" || r.Sector.Text == "" {
			continue
		}
		var a agg
		for _, j := range bySector[r.sectorID] {
			if j == i {
				continue
			}
			a.n++
			a.sum += *rows[j].sortChange
		}
		if a.n == 0 {
			r.Sector.Reason = "같은 섹터 다른 움직임 종목 없음"
			continue
		}
		r.Sector.Reason = fmt.Sprintf("동반 %d종목 · 평균 %s (전일 대비)", a.n, pct(a.sum/float64(a.n)))
	}
}

// moversSection reads stored inputs through the short-lived snapshot cache.
func (s server) moversSection(ctx context.Context, market string) *moverSection {
	if s.movers == nil || market != "kr" {
		return nil
	}
	now := nowFunc()
	var data MoverData
	var err error
	cached := false
	if s.moverSnapshot != nil {
		data, cached, err = s.moverSnapshot.read(ctx, s.movers, now)
	} else {
		data, err = s.movers.ReadMovers(ctx, now)
	}
	if err != nil {
		return &moverSection{Defined: true, Market: market, Date: tradingDay("kr", now), ViewSession: currentSessionAt("kr", now), Refresh: moverRefreshSeconds(now), RefreshText: moverRefreshText(now), Reason: "움직임 자료를 불러올 수 없습니다."}
	}
	if data.ReadAt.IsZero() {
		data.ReadAt = now // an unwrapped read happened just now
	}
	if cached {
		observe.CacheUsed(ctx, data.ReadAt)
	}
	section := buildMovers(data, now)
	section.Market = market
	return &section
}

func moverStateClass(state string) string { return strings.ReplaceAll(state, "_", "-") }

// moverRefreshWindow reports the weekday 08:00-20:00 KST window where the
// movers fragment polls every 15 seconds. Holidays count as weekdays.
func moverRefreshWindow(now time.Time) bool {
	k := now.In(kst)
	switch k.Weekday() {
	case time.Saturday, time.Sunday:
		return false
	}
	tod := time.Duration(k.Hour())*time.Hour + time.Duration(k.Minute())*time.Minute +
		time.Duration(k.Second())*time.Second + time.Duration(k.Nanosecond())
	return tod >= 8*time.Hour && tod <= 20*time.Hour
}

// moverRefreshSeconds is the fragment poll interval: 15 seconds in the
// weekday window, and otherwise the wait to the next weekday 08:00 KST,
// clamped to 15..300 seconds.
func moverRefreshSeconds(now time.Time) int {
	if moverRefreshWindow(now) {
		return 15
	}
	k := now.In(kst)
	next := time.Date(k.Year(), k.Month(), k.Day(), 8, 0, 0, 0, kst)
	if !k.Before(next) {
		next = next.AddDate(0, 0, 1)
	}
	for next.Weekday() == time.Saturday || next.Weekday() == time.Sunday {
		next = next.AddDate(0, 0, 1)
	}
	secs := int(math.Ceil(next.Sub(k).Seconds()))
	if secs < 15 {
		return 15
	}
	if secs > 300 {
		return 300
	}
	return secs
}

func moverRefreshText(now time.Time) string {
	if moverRefreshWindow(now) {
		return "저장 분봉을 15초마다 확인합니다"
	}
	return "장외 시간이라 5분마다 확인합니다"
}

func moverSessionActive(now time.Time) bool {
	return currentSessionAt("kr", now) != "미확인"
}

// moverFreshness builds the movers' three times and the reason a value is
// stale. During an active KR session the stored minutes should be within
// moverBasisLag: a later newest receipt is a collection
// delay, and an old read time is a board read that was not renewed.
func moverFreshness(d MoverData, now, basis, received time.Time) freshnessView {
	v := freshnessView{Generated: "읽은 기록 없음", Basis: "저장 분봉 없음", Receipt: "수신 기록 없음"}
	if !d.ReadAt.IsZero() {
		v.Generated = d.ReadAt.In(kst).Format("2006-01-02 15:04:05 KST")
	}
	if !basis.IsZero() {
		v.Basis = "저장 분봉 " + date(basis)
	}
	if !received.IsZero() {
		v.Receipt = date(received)
	}
	if kept, ok := d.Stale["분봉"]; ok {
		v.Reason = "분봉 읽기 실패로 " + date(kept) + "에 읽은 값을 유지합니다"
		return v
	}
	if reason, ok := d.Gaps["분봉"]; ok {
		v.Reason = "분봉 " + reason
		return v
	}
	if d.ReadFailed {
		v.Reason = "갱신 실패 · 마지막으로 읽은 분봉을 표시합니다"
		return v
	}
	if !moverSessionActive(now) {
		return v
	}
	// An overdue board read comes first: the cached values cannot show a
	// collection delay, and the clock is not the time they were read. The lag
	// is judged at the read, and the receipt stays a separate time.
	if !d.ReadAt.IsZero() && now.Sub(d.ReadAt) > 2*time.Minute {
		v.Reason = fmt.Sprintf("읽기 지연 · 이 자료는 %d분 전에 읽은 값입니다", int(now.Sub(d.ReadAt).Minutes()))
		if !basis.IsZero() && d.ReadAt.Sub(basis) > moverBasisLag {
			v.Reason += fmt.Sprintf(" · 읽은 시점에도 최신 저장 분봉이 %d분 뒤처져 있었습니다", int(d.ReadAt.Sub(basis).Minutes()))
		}
		return v
	}
	// Collection lag is how far the newest stored minute trails the clock, not
	// how old the last receipt is: a backfill can make an old minute arrive
	// just now.
	switch {
	case !basis.IsZero() && now.Sub(basis) > moverBasisLag:
		v.Reason = fmt.Sprintf("수집 지연 · 최신 저장 분봉이 현재보다 %d분 뒤처져 있습니다 (읽기는 정상, 마지막 수신 %s)", int(now.Sub(basis).Minutes()), v.Receipt)
	case !received.IsZero() && now.Sub(received) > 2*moverRunInterval:
		v.Reason = fmt.Sprintf("수집 지연 · 마지막 분봉 수신 후 %d분 (읽기는 정상)", int(now.Sub(received).Minutes()))
	}
	return v
}
