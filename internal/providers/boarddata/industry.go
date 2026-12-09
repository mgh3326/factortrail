package boarddata

import (
	"context"
	"time"

	"github.com/mgh3326/factortrail/internal/board"
)

const (
	// industrySessionLookbackDays reaches back past 252 sessions plus the
	// anchor fallbacks (one year of KRX sessions is about 250 weekdays less
	// holidays).
	industrySessionLookbackDays = 460

	industrySessionsQuery = `SELECT ((time AT TIME ZONE 'Asia/Seoul')::date)::text
		FROM public.kr_candles_1d
		WHERE venue = 'KRX' AND symbol = $1 AND time >= $2::timestamptz
		ORDER BY time`
	industryMembersQuery = `SELECT u.symbol, u.name, COALESCE(s.source_key, ''), COALESCE(s.name_kr, s.name_en, s.source_key, '')
		FROM public.kr_symbol_universe AS u
		LEFT JOIN public.symbol_sectors AS s ON s.id = u.sector_id AND s.market = 'kr'
		WHERE u.is_active IS TRUE`
	// The bar read joins one KST-day range per wanted date, so it uses the
	// time index instead of scanning a year of bars.
	industryBarsQuery = `SELECT c.symbol, d.day::text, c.close::double precision, c.ingested_at
		FROM unnest($1::date[]) AS d(day)
		JOIN public.kr_candles_1d AS c
		  ON c.venue = 'KRX'
		 AND c.time >= (d.day::timestamp AT TIME ZONE 'Asia/Seoul')
		 AND c.time < ((d.day + 1)::timestamp AT TIME ZONE 'Asia/Seoul')
		JOIN public.kr_symbol_universe AS u ON u.symbol = c.symbol AND u.is_active IS TRUE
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
	rows, err := p.pool.Query(readCtx, industrySessionsQuery, board.IndustryReferenceSymbol, from)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var day string
		if err := rows.Scan(&day); err != nil {
			rows.Close()
			return out, err
		}
		out.Sessions = append(out.Sessions, day)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return out, err
	}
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
			if err := brows.Scan(&symbol, &day, &bar.Close, &bar.StoredAt); err != nil {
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
