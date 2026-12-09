package boarddata

import (
	"context"
	"sort"
	"time"

	"github.com/mgh3326/factortrail/internal/board"
)

const (
	// industrySessionLookbackDays reaches back past 252 sessions plus the
	// anchor fallbacks (one year of KRX sessions is about 250 weekdays less
	// holidays).
	industrySessionLookbackDays = 460

	// A session is a date on which at least $3 of the $2 reference symbols
	// stored a daily bar. Counting a basket instead of one symbol means a
	// single halt or late write neither removes a session nor shifts the
	// offsets, and the (symbol, venue, time) index keeps the read small; a
	// market-wide count over every bar exceeds the 1.5 s statement timeout.
	industrySessionsQuery = `SELECT time
		FROM public.kr_candles_1d
		WHERE venue = 'KRX' AND symbol = ANY($2::text[]) AND time >= $1::timestamptz
		GROUP BY time
		HAVING COUNT(*) >= $3::int
		ORDER BY time`
	// Dates whose official closes cover the whole market. The table is
	// insert-only, so such a row is settlement evidence that cannot change; a
	// one-date or one-market import has too few rows to count as the feed.
	industryOfficialDaysQuery = `SELECT session_date::text
		FROM public.krx_official_daily
		WHERE close_price IS NOT NULL AND session_date >= $1::date
		GROUP BY session_date
		HAVING COUNT(*) >= $2::int
		ORDER BY session_date`
	industryMembersQuery = `SELECT u.symbol, u.name, COALESCE(s.source_key, ''), COALESCE(s.name_kr, s.name_en, s.source_key, '')
		FROM public.kr_symbol_universe AS u
		LEFT JOIN public.symbol_sectors AS s ON s.id = u.sector_id AND s.market = 'kr'
		WHERE u.is_active IS TRUE`
	// The bar read joins one KST-day range per wanted date, so it uses the
	// time index instead of scanning a year of bars.
	industryBarsQuery = `SELECT c.symbol, d.day::text, c.close::double precision, c.ingested_at,
			o.close_price::double precision, o.listed_shares::double precision
		FROM unnest($1::date[]) AS d(day)
		JOIN public.kr_candles_1d AS c
		  ON c.venue = 'KRX'
		 AND c.time >= (d.day::timestamp AT TIME ZONE 'Asia/Seoul')
		 AND c.time < ((d.day + 1)::timestamp AT TIME ZONE 'Asia/Seoul')
		JOIN public.kr_symbol_universe AS u ON u.symbol = c.symbol AND u.is_active IS TRUE
		LEFT JOIN public.krx_official_daily AS o ON o.symbol = c.symbol AND o.session_date = d.day
		WHERE u.sector_id IS NOT NULL`
	// The newest 1-day top-gainers snapshot received on the session date
	// before its daily settlement.
	industryTossQuery = `SELECT s.first_received_at, r.rank, r.name, r.change_rate::double precision
		FROM research.toss_sector_ranking_rows AS r
		JOIN research.toss_sector_ranking_snapshots AS s ON s.id = r.snapshot_id
		WHERE s.id = (
			SELECT id FROM research.toss_sector_ranking_snapshots
			WHERE market = 'KR' AND ranking_type = 'TOP_GAINERS' AND duration = '1d'
			  AND first_received_at >= $1::timestamptz AND first_received_at < $2::timestamptz
			ORDER BY first_received_at DESC LIMIT 1)
		ORDER BY r.rank`
)

// ReadIndustryBars reads the KRX session dates, the sector-mapped members and
// the daily bars of the dates the industry ranking needs. All reads are fixed,
// schema-qualified SELECTs.
func (p *Postgres) ReadIndustryBars(ctx context.Context, now time.Time) (board.IndustryBars, error) {
	readCtx, cancel := context.WithTimeout(ctx, 2*operationTimeout)
	defer cancel()
	var out board.IndustryBars
	from := now.AddDate(0, 0, -industrySessionLookbackDays)
	rows, err := p.pool.Query(readCtx, industrySessionsQuery, from, board.IndustrySessionBasket, board.IndustryMinSessionBasket)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var at time.Time
		if err := rows.Scan(&at); err != nil {
			rows.Close()
			return out, err
		}
		out.Sessions = append(out.Sessions, at.In(kst).Format(time.DateOnly))
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return out, err
	}
	orows, err := p.pool.Query(readCtx, industryOfficialDaysQuery, from.In(kst).Format(time.DateOnly), board.IndustryMinOfficialRows)
	if err != nil {
		return out, err
	}
	for orows.Next() {
		var day string
		if err := orows.Scan(&day); err != nil {
			orows.Close()
			return out, err
		}
		out.OfficialDays = append(out.OfficialDays, day)
	}
	orows.Close()
	if err := orows.Err(); err != nil {
		return out, err
	}
	// Dates with a complete official feed are sessions even if the basket
	// missed them; the merged calendar drives the offsets and the bar dates.
	out.Sessions = board.IndustryMergeSessions(out.Sessions, out.OfficialDays)
	dates := board.IndustryBarDates(out.Sessions, now)

	members := map[string]*board.IndustryMember{}
	mrows, err := p.pool.Query(readCtx, industryMembersQuery)
	if err != nil {
		return out, err
	}
	for mrows.Next() {
		var symbol, name, key, sector string
		if err := mrows.Scan(&symbol, &name, &key, &sector); err != nil {
			mrows.Close()
			return out, err
		}
		out.Universe++
		if key == "" {
			continue
		}
		members[symbol] = &board.IndustryMember{
			Symbol: symbol, Name: name, SectorKey: key, SectorName: sector,
			Bars: map[string]board.IndustryBar{},
		}
	}
	mrows.Close()
	if err := mrows.Err(); err != nil {
		return out, err
	}
	if len(dates) > 0 {
		brows, err := p.pool.Query(readCtx, industryBarsQuery, dates)
		if err != nil {
			return out, err
		}
		for brows.Next() {
			var symbol, day string
			var bar board.IndustryBar
			if err := brows.Scan(&symbol, &day, &bar.Close, &bar.StoredAt, &bar.Official, &bar.OfficialShares); err != nil {
				brows.Close()
				return out, err
			}
			if m := members[symbol]; m != nil {
				m.Bars[day] = bar
			}
		}
		brows.Close()
		if err := brows.Err(); err != nil {
			return out, err
		}
	}
	out.Members = make([]board.IndustryMember, 0, len(members))
	for _, m := range members {
		out.Members = append(out.Members, *m)
	}
	sort.Slice(out.Members, func(i, j int) bool { return out.Members[i].Symbol < out.Members[j].Symbol })
	return out, nil
}

// ReadIndustryToss reads Toss's sector ranking for one KST session date.
func (p *Postgres) ReadIndustryToss(ctx context.Context, date string) (*board.IndustryToss, error) {
	day, err := time.ParseInLocation(time.DateOnly, date, kst)
	if err != nil {
		return nil, err
	}
	readCtx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	rows, err := p.pool.Query(readCtx, industryTossQuery, day, day.Add(20*time.Hour))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out *board.IndustryToss
	for rows.Next() {
		var at time.Time
		var row board.IndustryTossRow
		if err := rows.Scan(&at, &row.Rank, &row.Name, &row.ChangeRate); err != nil {
			return nil, err
		}
		if out == nil {
			out = &board.IndustryToss{SnapshotAt: at}
		}
		out.Rows = append(out.Rows, row)
	}
	return out, rows.Err()
}
