package boarddata

import (
	"context"
	"errors"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/mgh3326/factortrail/internal/board"
	"github.com/mgh3326/factortrail/internal/markettime"
)

var kst = markettime.KST

const (
	// maxMoverSymbols bounds the minute-bar read: the newest first captures win.
	maxMoverSymbols   = 60
	maxListedSymbols  = 200
	krxClose          = 15*time.Hour + 30*time.Minute
	krxOpen           = 9 * time.Hour
	usualLookbackDays = 21
	// prevSessionLookbackDays bounds the previous-session search: long
	// enough to step over any KRX holiday stretch, short enough that a
	// stale ingest yields no pin (기준 미확인) instead of an older close.
	prevSessionLookbackDays = 15
)

var shortCode = regexp.MustCompile(`^[0-9A-Z]{6}$`)

const (
	moverCapturesQuery = `SELECT symbol, MAX(name), MIN(snapshot_at)
		FROM public.invest_momentum_event_snapshots
		WHERE trading_date = $1::date AND market = 'kr'
		GROUP BY symbol
		ORDER BY MIN(snapshot_at) DESC`
	// first_received_at is added by AT (hk 8203). It is read on its own so a
	// missing column leaves it absent instead of failing the captures.
	moverReceivedQuery = `SELECT symbol, MIN(first_received_at)
		FROM public.invest_momentum_event_snapshots
		WHERE trading_date = $1::date AND market = 'kr'
		GROUP BY symbol`
	moverCaptureOneQuery = `SELECT MAX(name), MIN(snapshot_at)
		FROM public.invest_momentum_event_snapshots
		WHERE trading_date = $1::date AND market = 'kr' AND symbol = $2`
	moverReceivedOneQuery = `SELECT MIN(first_received_at)
		FROM public.invest_momentum_event_snapshots
		WHERE trading_date = $1::date AND market = 'kr' AND symbol = $2`
	listedInvestorQuery = `SELECT DISTINCT r.symbol
		FROM research.toss_investor_ranking_rows AS r
		JOIN research.toss_investor_ranking_snapshots AS s ON s.id = r.snapshot_id
		WHERE (s.first_received_at AT TIME ZONE 'Asia/Seoul')::date = $1::date
		LIMIT 400`
	listedSectorQuery = `SELECT DISTINCT m.symbol
		FROM research.toss_sector_ranking_rows AS r
		JOIN research.toss_sector_ranking_snapshots AS s ON s.id = r.snapshot_id
		JOIN research.toss_sector_members AS m
		  ON m.sector_id = r.sector_id
		 AND m.version_id = (SELECT MAX(id) FROM research.toss_sector_tree_versions)
		WHERE s.market = 'KR' AND s.ranking_type = 'TOP_GAINERS' AND s.duration = '1d' AND r.rank <= 3
		  AND (s.first_received_at AT TIME ZONE 'Asia/Seoul')::date = $1::date
		LIMIT 400`
	// Movers display prices and receipt times as the board first knew them.
	moverBarsQuery = `SELECT symbol, time AS time_utc, venue, session_segment, open::double precision, close::double precision,
			value::double precision, retrieved_at
		FROM public.kr_candles_1m_evidence
		WHERE session_date_kst = $1::date AND symbol = ANY($2::text[])
		ORDER BY symbol, time`
	// This probe needs row existence only, so base-table OHLCV values are unused.
	barExistsQuery = `SELECT DISTINCT symbol FROM public.kr_candles_1m
		WHERE session_date_kst = $1::date AND symbol = ANY($2::text[])`
	prevCloseOfficialQuery = `SELECT DISTINCT ON (symbol) symbol, close_price::double precision, session_date::text
		FROM public.krx_official_daily
		WHERE symbol = ANY($1::text[]) AND session_date = $2::date AND close_price IS NOT NULL
		ORDER BY symbol, session_date DESC`
	prevCloseCandlesQuery = `SELECT DISTINCT ON (symbol) symbol, close::double precision,
			((time AT TIME ZONE 'Asia/Seoul')::date)::text
		FROM public.kr_candles_1d
		WHERE venue = 'KRX' AND symbol = ANY($1::text[]) AND (time AT TIME ZONE 'Asia/Seoul')::date = $2::date AND close IS NOT NULL
		ORDER BY symbol, time DESC`
	// prevSessionDatesQuery lists official session dates and dates with stored
	// daily/minute presence; its minute check reads the base table because it
	// only needs the timestamp and session key, not first-receipt OHLCV. The reference-symbol daily lookup uses Go-computed
	// KST bounds; fallback existence probes check one weekday at a time with
	// time ranges and stop at the first row, so a holiday or missing session
	// never causes an older session to be selected.
	prevSessionDatesQuery = `SELECT DISTINCT session_date::text FROM public.krx_official_daily
		WHERE session_date < $1::date AND session_date >= $1::date - $2::int
		UNION
		SELECT ((time AT TIME ZONE 'Asia/Seoul')::date)::text FROM public.kr_candles_1d
		WHERE venue = 'KRX' AND symbol = '005930' AND time >= $3::timestamptz AND time < $4::timestamptz
		UNION
		SELECT d.session_date::text FROM (
			SELECT ($1::date - day_offset)::date AS session_date
			FROM generate_series(1, $2::int) AS offsets(day_offset)
			WHERE EXTRACT(ISODOW FROM $1::date - day_offset) BETWEEN 1 AND 5
		) AS d
		WHERE EXISTS (
			SELECT 1 FROM public.kr_candles_1d AS c
			WHERE c.venue = 'KRX'
			  AND c.time >= d.session_date::timestamp AT TIME ZONE 'Asia/Seoul'
			  AND c.time < (d.session_date + 1)::timestamp AT TIME ZONE 'Asia/Seoul'
			LIMIT 1
		)
		OR EXISTS (
			SELECT 1 FROM public.kr_candles_1m AS m
			WHERE m.venue = 'KRX' AND m.session_date_kst = d.session_date
			  AND m.time >= d.session_date::timestamp AT TIME ZONE 'Asia/Seoul'
			  AND m.time < (d.session_date + 1)::timestamp AT TIME ZONE 'Asia/Seoul'
			LIMIT 1
		)`
	// Historical traded-value comparisons use first-receipt values, not later corrections.
	usualQuery = `SELECT symbol, session_date_kst::text, SUM(value)::double precision
		FROM public.kr_candles_1m_evidence
		WHERE symbol = ANY($1::text[]) AND venue = 'KRX'
		  AND session_date_kst < $2::date AND session_date_kst >= $2::date - $4::int
		  AND time >= (($2::date - $4::int)::timestamp AT TIME ZONE 'Asia/Seoul')
		  AND time < ($2::date::timestamp AT TIME ZONE 'Asia/Seoul')
		  AND (time AT TIME ZONE 'Asia/Seoul')::time >= TIME '09:00'
		  AND (time AT TIME ZONE 'Asia/Seoul')::time < $3::time
		GROUP BY symbol, session_date_kst
		HAVING COUNT(value) = COUNT(*)
		  AND MIN((time AT TIME ZONE 'Asia/Seoul')::time) = TIME '09:00'`
	sectorQuery = `SELECT u.symbol, u.name, COALESCE(s.id::text, ''), COALESCE(s.name_kr, s.name_en, '')
		FROM public.kr_symbol_universe AS u
		LEFT JOIN public.symbol_sectors AS s ON s.id = u.sector_id
		WHERE u.symbol = ANY($1::text[])`
)

// ReadCapture reads one symbol's first mover capture for a KST trading date.
func (p *Postgres) ReadCapture(ctx context.Context, date, symbol string) (*board.MoverCapture, error) {
	readCtx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	var name *string
	var at *time.Time
	if err := p.pool.QueryRow(readCtx, moverCaptureOneQuery, date, symbol).Scan(&name, &at); err != nil {
		return nil, err
	}
	if at == nil {
		return nil, nil
	}
	capture := &board.MoverCapture{Symbol: symbol, CapturedAt: *at}
	if name != nil {
		capture.Name = *name
	}
	var received *time.Time
	if err := p.pool.QueryRow(readCtx, moverReceivedOneQuery, date, symbol).Scan(&received); err == nil && received != nil {
		capture.SourceReceivedAt = received
	}
	return capture, nil
}

// ReadMovers reads today's movers with fixed, read-only queries. Every input
// besides the captures themselves degrades on its own: a missing grant or a
// failed query leaves that input empty and names it in Gaps.
func (p *Postgres) ReadMovers(ctx context.Context, now time.Time) (board.MoverData, error) {
	local := now.In(kst)
	data := board.MoverData{
		Date: local.Format("2006-01-02"), Names: map[string]string{}, Bars: map[string][]board.MoverBar{},
		PrevClose: map[string]board.PrevClose{}, Usual: map[string][]board.SessionValue{},
		Sectors: map[string]board.SymbolSector{}, Gaps: map[string]string{},
	}
	ctx, cancel := context.WithTimeout(ctx, 4*operationTimeout)
	defer cancel()

	rows, err := p.pool.Query(ctx, moverCapturesQuery, data.Date)
	if err != nil {
		return data, err
	}
	var captures []board.MoverCapture
	for rows.Next() {
		var c board.MoverCapture
		var name *string
		if err := rows.Scan(&c.Symbol, &name, &c.CapturedAt); err != nil {
			rows.Close()
			return data, err
		}
		if name != nil {
			c.Name = *name
		}
		captures = append(captures, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return data, err
	}
	if len(captures) > maxMoverSymbols {
		data.HiddenCaptures = len(captures) - maxMoverSymbols
		captures = captures[:maxMoverSymbols]
	}
	data.Captures = captures
	capturedSymbols := make([]string, 0, len(captures))
	for _, c := range captures {
		capturedSymbols = append(capturedSymbols, c.Symbol)
	}
	capturedSet := map[string]bool{}
	for _, s := range capturedSymbols {
		capturedSet[s] = true
	}

	var mu sync.Mutex
	var wg sync.WaitGroup
	gap := func(key string, err error, reason string) {
		if err != nil {
			mu.Lock()
			data.Gaps[key] = reason
			mu.Unlock()
		}
	}
	run := func(fn func()) {
		wg.Add(1)
		go func() { defer wg.Done(); fn() }()
	}

	// Listed (ranking) symbols that are not movers: the not_selected universe.
	var listedInvestor, listedSector []string
	run(func() {
		syms, err := p.symbols(ctx, listedInvestorQuery, data.Date)
		gap("토스 투자자 순위", err, "읽을 수 없음")
		mu.Lock()
		listedInvestor = syms
		mu.Unlock()
	})
	run(func() {
		syms, err := p.symbols(ctx, listedSectorQuery, data.Date)
		gap("토스 섹터 상승 순위", err, "읽을 수 없음")
		mu.Lock()
		listedSector = syms
		mu.Unlock()
	})
	run(func() {
		r, err := p.pool.Query(ctx, moverReceivedQuery, data.Date)
		if err != nil {
			return // column not yet recorded by AT: leave the receipt absent
		}
		defer r.Close()
		received := map[string]time.Time{}
		for r.Next() {
			var sym string
			var at *time.Time
			if r.Scan(&sym, &at) == nil && at != nil {
				received[sym] = *at
			}
		}
		mu.Lock()
		for i := range data.Captures {
			if at, ok := received[data.Captures[i].Symbol]; ok {
				at := at
				data.Captures[i].SourceReceivedAt = &at
			}
		}
		mu.Unlock()
	})
	wg.Wait()

	listed := make([]board.ListedSymbol, 0, len(listedInvestor)+len(listedSector))
	listedSet := map[string]bool{}
	add := func(syms []string, source string) {
		for _, s := range syms {
			if !shortCode.MatchString(s) || capturedSet[s] || listedSet[s] || len(listedSet) >= maxListedSymbols {
				continue
			}
			listedSet[s] = true
			listed = append(listed, board.ListedSymbol{Symbol: s, Source: source})
		}
	}
	add(listedInvestor, "토스 투자자 순위")
	add(listedSector, "토스 섹터 상승 순위")
	data.Listed = listed
	listedSymbols := make([]string, 0, len(listed))
	for _, l := range listed {
		listedSymbols = append(listedSymbols, l.Symbol)
	}
	all := append(append([]string(nil), capturedSymbols...), listedSymbols...)

	cutoff := local
	if tod := time.Duration(local.Hour())*time.Hour + time.Duration(local.Minute())*time.Minute; tod > krxClose {
		cutoff = time.Date(local.Year(), local.Month(), local.Day(), 15, 30, 0, 0, kst)
	}
	cutoff = cutoff.Truncate(time.Minute)
	data.UsualCutoff = cutoff

	run(func() {
		if len(capturedSymbols) == 0 {
			return
		}
		bars, err := p.moverBars(ctx, data.Date, capturedSymbols)
		gap("분봉", err, "읽을 수 없음")
		mu.Lock()
		for sym, b := range bars {
			data.Bars[sym] = append(data.Bars[sym], b...)
		}
		mu.Unlock()
	})
	run(func() {
		if len(listedSymbols) == 0 {
			return
		}
		have, err := p.symbols(ctx, barExistsQuery, data.Date, listedSymbols)
		gap("분봉 존재 여부", err, "읽을 수 없음")
		mu.Lock()
		for _, s := range have {
			data.Bars[s] = append(data.Bars[s], board.MoverBar{}) // existence only
		}
		mu.Unlock()
	})
	run(func() {
		prev, err := p.prevClose(ctx, data.Date, capturedSymbols)
		gap("전일 종가", err, "읽을 수 없음")
		mu.Lock()
		data.PrevClose = prev
		mu.Unlock()
	})
	run(func() {
		if len(capturedSymbols) == 0 || krMinute(cutoff) <= krxOpen {
			return
		}
		usual, err := p.usual(ctx, data.Date, cutoff, capturedSymbols)
		gap("동시각 거래대금", err, "읽을 수 없음")
		mu.Lock()
		data.Usual = usual
		mu.Unlock()
	})
	run(func() {
		names, sectors, err := p.sectors(ctx, all)
		gap("섹터", err, "섹터 자료를 읽을 수 없음")
		mu.Lock()
		data.Names, data.Sectors = names, sectors
		mu.Unlock()
	})
	wg.Wait()
	return data, nil
}

func krMinute(t time.Time) time.Duration {
	k := t.In(kst)
	return time.Duration(k.Hour())*time.Hour + time.Duration(k.Minute())*time.Minute
}

func (p *Postgres) symbols(ctx context.Context, query string, args ...any) ([]string, error) {
	rows, err := p.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func (p *Postgres) moverBars(ctx context.Context, date string, symbols []string) (map[string][]board.MoverBar, error) {
	rows, err := p.pool.Query(ctx, moverBarsQuery, date, symbols)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]board.MoverBar{}
	for rows.Next() {
		var sym string
		var b board.MoverBar
		if err := rows.Scan(&sym, &b.At, &b.Venue, &b.Segment, &b.Open, &b.Close, &b.Value, &b.ReceivedAt); err != nil {
			return nil, err
		}
		out[sym] = append(out[sym], b)
	}
	return out, rows.Err()
}

// prevClose reads the previous XKRX session's value only: the official KRX
// daily close for that session when present, else the stored KRX daily
// candle of the same session. When both exist the candle's value is kept
// beside the official close so the board can mark a difference. The session is
// pinned once for every symbol, so a missing session never falls back to an
// older session's close; when both are absent the symbol stays out and the
// board shows 기준 미확인.
func (p *Postgres) prevClose(ctx context.Context, date string, symbols []string) (map[string]board.PrevClose, error) {
	out := map[string]board.PrevClose{}
	if len(symbols) == 0 {
		return out, nil
	}
	pin, err := p.prevSession(ctx, date)
	if err != nil {
		return out, err
	}
	if pin == "" {
		return out, nil
	}
	read := func(query, source string) error {
		rows, err := p.pool.Query(ctx, query, symbols, pin)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var sym, day string
			var close float64
			if err := rows.Scan(&sym, &close, &day); err != nil {
				return err
			}
			addPrevClose(out, sym, board.PrevClose{Close: close, Date: day, Source: source})
		}
		return rows.Err()
	}
	errOfficial := read(prevCloseOfficialQuery, "krx_official_daily")
	errCandles := read(prevCloseCandlesQuery, "kr_candles_1d")
	if errOfficial != nil && errCandles != nil {
		return out, errors.Join(errOfficial, errCandles)
	}
	return out, nil
}

// addPrevClose records one stored value of the pinned session. The first one
// stays the basis (the official close is read first); a stored daily candle
// that follows an official close is kept beside it.
func addPrevClose(out map[string]board.PrevClose, symbol string, next board.PrevClose) {
	basis, ok := out[symbol]
	switch {
	case !ok:
		out[symbol] = next
	case basis.Source == "krx_official_daily" && next.Source == "kr_candles_1d" && basis.Date == next.Date:
		value := next.Close
		basis.StoredDaily = &value
		out[symbol] = basis
	}
}

// SessionCalendar reports whether a KST date (2006-01-02) was an XKRX
// regular session. The AT session-observation endpoint is the calendar: it
// knows market holidays and early closes that stored rows cannot tell apart
// from a missing ingest.
type SessionCalendar interface {
	IsKRXSession(ctx context.Context, date string) (bool, error)
}

// memoCalendar memoizes IsKRXSession per date: a past date's session-hood
// never changes, so every trading date resolves the calendar once and a
// calendar outage on a later poll reuses the cached answers instead of
// spending the read's deadline again. Errors are never cached.
type memoCalendar struct {
	mu    sync.Mutex
	cache map[string]bool
	next  SessionCalendar
}

func newMemoCalendar(next SessionCalendar) *memoCalendar {
	return &memoCalendar{next: next}
}

func (m *memoCalendar) IsKRXSession(ctx context.Context, date string) (bool, error) {
	m.mu.Lock()
	if session, ok := m.cache[date]; ok {
		m.mu.Unlock()
		return session, nil
	}
	m.mu.Unlock()
	session, err := m.next.IsKRXSession(ctx, date)
	if err != nil {
		return false, err
	}
	m.mu.Lock()
	if m.cache == nil {
		m.cache = map[string]bool{}
	}
	m.cache[date] = session
	m.mu.Unlock()
	return session, nil
}

// prevSession resolves the previous XKRX session before the movers trading
// date from the AT/XKRX calendar first: weekends and calendar holidays step
// aside, and the first calendar session back is pinned even when nothing is
// stored for it, so an open trading day with missing data shows 기준 미확인
// instead of an older close. When no calendar is wired or it fails, the
// stored session dates decide as before: the newest weekday with a KRX row
// in any of the official daily, stored daily or minute tables. The pin is
// global to every symbol, so one table's gap for that session cannot pull in
// an older session's close; when nothing is stored in the lookback window
// there is no pin and the board shows 기준 미확인.
func (p *Postgres) prevSession(ctx context.Context, date string) (string, error) {
	if p.calendar != nil {
		if pin, ok := resolvePrevSession(ctx, date, p.calendar); ok {
			return pin, nil
		}
	}
	start, end, err := prevSessionDateBounds(date)
	if err != nil {
		return "", err
	}
	rows, err := p.pool.Query(ctx, prevSessionDatesQuery, date, prevSessionLookbackDays, start, end)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	have := map[string]bool{}
	for rows.Next() {
		var day string
		if err := rows.Scan(&day); err != nil {
			return "", err
		}
		have[day] = true
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	return walkPrevSession(date, have), nil
}

func prevSessionDateBounds(date string) (time.Time, time.Time, error) {
	end, err := time.ParseInLocation("2006-01-02", date, kst)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	return end.AddDate(0, 0, -prevSessionLookbackDays), end, nil
}

// resolvePrevSession walks back over weekends and calendar holidays to the
// previous XKRX regular session. It reports false when the calendar fails so
// the caller falls back to the stored session dates. A calendar session with
// nothing stored still pins, so missing data never falls back to an older
// close. It is pure apart from the calendar, so the holiday stepping is
// unit-testable without a database.
func resolvePrevSession(ctx context.Context, date string, calendar SessionCalendar) (string, bool) {
	d, err := time.Parse("2006-01-02", date)
	if err != nil {
		return "", true
	}
	for range prevSessionLookbackDays {
		d = d.AddDate(0, 0, -1)
		if wd := d.Weekday(); wd == time.Saturday || wd == time.Sunday {
			continue
		}
		day := d.Format("2006-01-02")
		session, err := calendar.IsKRXSession(ctx, day)
		if err != nil {
			return "", false
		}
		if session {
			return day, true
		}
	}
	return "", true
}

// walkPrevSession steps back over weekends and dateless days to the newest
// stored session date. It is the no-calendar fallback, kept pure so the
// stepping stays unit-testable without a database.
func walkPrevSession(date string, have map[string]bool) string {
	d, err := time.Parse("2006-01-02", date)
	if err != nil {
		return ""
	}
	for range prevSessionLookbackDays {
		d = d.AddDate(0, 0, -1)
		if wd := d.Weekday(); wd == time.Saturday || wd == time.Sunday {
			continue
		}
		if day := d.Format("2006-01-02"); have[day] {
			return day
		}
	}
	return ""
}

func (p *Postgres) usual(ctx context.Context, date string, cutoff time.Time, symbols []string) (map[string][]board.SessionValue, error) {
	rows, err := p.pool.Query(ctx, usualQuery, symbols, date, cutoff.In(kst).Format("15:04"), usualLookbackDays)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]board.SessionValue{}
	for rows.Next() {
		var sym string
		var v board.SessionValue
		if err := rows.Scan(&sym, &v.Date, &v.Value); err != nil {
			return nil, err
		}
		out[sym] = append(out[sym], v)
	}
	for sym := range out {
		sort.Slice(out[sym], func(i, j int) bool { return out[sym][i].Date > out[sym][j].Date })
	}
	return out, rows.Err()
}

func (p *Postgres) sectors(ctx context.Context, symbols []string) (map[string]string, map[string]board.SymbolSector, error) {
	names, sectors := map[string]string{}, map[string]board.SymbolSector{}
	if len(symbols) == 0 {
		return names, sectors, nil
	}
	rows, err := p.pool.Query(ctx, sectorQuery, symbols)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var sym, name, id, sector string
		if err := rows.Scan(&sym, &name, &id, &sector); err != nil {
			return nil, nil, err
		}
		names[sym] = name
		if id != "" {
			sectors[sym] = board.SymbolSector{ID: id, Name: strings.TrimSpace(sector)}
		}
	}
	return names, sectors, rows.Err()
}
