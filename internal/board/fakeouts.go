package board

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/mgh3326/factortrail/internal/observe"
)

// The candidate list (hk 9145) is the newest false-breakout signals of the
// pattern scan's universe, each read out of the chart of its symbol. Nothing is
// stored; one scan of a market and timeframe is shared for patternCacheTTL, and
// a symbol is detected again only when its bars or saved lines change.
const (
	// fakeoutListWindow is how many of a symbol's last completed bars the list
	// tests; the symbol chart tests its whole window.
	fakeoutListWindow = 20
	// fakeoutListRows bounds the page: the newest signals after filtering.
	fakeoutListRows = 200
)

type fakeoutListRow struct {
	fakeoutRow
	Market, Symbol, Name, TF, URL string
}

type fakeoutScan struct {
	Rows     []fakeoutListRow
	Failures []scanFailure
	Symbols  int
	Note     string
	ReadAt   time.Time
}

type fakeoutFilter struct{ Market, TF, Direction, Type string }

func parseFakeoutFilter(q url.Values) (fakeoutFilter, bool) {
	for key := range q {
		if key != "market" && key != "tf" && key != "direction" && key != "type" {
			return fakeoutFilter{}, false
		}
	}
	f := fakeoutFilter{Market: q.Get("market"), TF: q.Get("tf"), Direction: q.Get("direction"), Type: q.Get("type")}
	ok := (f.Market == "" || patternMarketNames[f.Market] != "") &&
		(f.TF == "" || f.TF == "1h" || f.TF == "1d") &&
		(f.Direction == "" || fakeoutDirectionText[f.Direction] != "") &&
		(f.Type == "" || structKindLabel(f.Type) != f.Type)
	return f, ok
}

// match applies the direction and structure type filters. With a type, the row
// keeps only the structures of that type.
func (f fakeoutFilter) match(row fakeoutListRow) (fakeoutListRow, bool) {
	if f.Direction != "" && row.DirectionKey != f.Direction {
		return row, false
	}
	if f.Type != "" {
		row.Structures = slices.DeleteFunc(slices.Clone(row.Structures), func(s fakeoutStructure) bool { return s.Kind != f.Type })
	}
	return row, len(row.Structures) > 0
}

// scanFakeouts reads one group, shared for patternCacheTTL. As with the pattern
// scan, waiters share the load rather than tying it to one request context.
func (s server) scanFakeouts(ctx context.Context, group patternGroup) (fakeoutScan, error) {
	defer observe.ATWait(ctx)()
	return s.fakeouts.scans.Get(ctx, group, func(context.Context) (fakeoutScan, error) {
		ctx, cancel := context.WithTimeout(context.Background(), patternScanBudget)
		defer cancel()
		return s.readFakeouts(ctx, group)
	})
}

func (s server) readFakeouts(ctx context.Context, group patternGroup) (fakeoutScan, error) {
	now := nowFunc()
	scan := fakeoutScan{ReadAt: now}
	chart := s
	chart.predictions, chart.positions, chart.collectionUsage = nil, nil, nil
	chart.fakeoutWindow = fakeoutListWindow
	symbols, note, failures, err := s.groupUniverse(ctx, group, &chart, now)
	scan.Note = note
	if err != nil {
		scan.Symbols, scan.Failures = len(failures), failures
		return scan, err
	}
	scan.Symbols = len(symbols)
	out := scanUniverse(ctx, group, symbols, s.patterns.reads, func(ctx context.Context, symbol scanSymbol) ([]fakeoutListRow, string) {
		return chart.symbolFakeouts(ctx, group, symbol, now)
	})
	scan.Rows, scan.Failures = out.Items, out.Failures
	return scan, ctx.Err()
}

// symbolFakeouts builds the chart of one symbol and returns its signals, and
// why some or all of them could not be computed.
func (s server) symbolFakeouts(ctx context.Context, group patternGroup, symbol scanSymbol, now time.Time) ([]fakeoutListRow, string) {
	ctx, cancel := context.WithTimeout(ctx, patternSymbolBudget)
	defer cancel()
	view := s.chartFor(ctx, group.Market, symbol.Symbol, group.TF, now)
	switch {
	case view.Data == nil:
		return nil, unreadChartReason(ctx, view)
	case view.FakeoutErr != "":
		return nil, view.FakeoutErr
	}
	rows := make([]fakeoutListRow, len(view.FakeoutRows))
	for i, row := range view.FakeoutRows {
		rows[i] = fakeoutListRow{fakeoutRow: row, Market: patternMarketNames[group.Market], Symbol: symbol.Symbol,
			Name: symbol.Name, TF: group.TF, URL: chartLink(group.Market, symbol.Symbol, group.TF)}
	}
	// activeLines names the line symbol only after a successful read.
	if s.lines != nil && chartLineSymbol(group.Market, symbol.Symbol) != "" && view.LineSym == "" {
		return rows, "그린 선을 읽지 못해 그린 선 후보는 뺐습니다"
	}
	return rows, ""
}

type fakeoutSourceRow struct {
	Name, TF, ReadAt, Note string
	Symbols, Signals       int
}

type fakeoutsPage struct {
	fakeoutFilter
	Sources  []fakeoutSourceRow
	Rows     []fakeoutListRow
	Total    int
	Failures []patternFailureRow
}

func (fakeoutsPage) Window() int     { return fakeoutListWindow }
func (fakeoutsPage) Markets() []link { return patternsPage{}.Markets() }

func (fakeoutsPage) Types() []link {
	out := make([]link, len(structKinds))
	for i, k := range structKinds {
		out[i] = link{Name: k.Label, URL: k.Key}
	}
	return out
}

func newFakeoutsPage(filter fakeoutFilter, groups []patternGroup, scans []fakeoutScan, errs []error) fakeoutsPage {
	page := fakeoutsPage{fakeoutFilter: filter}
	for i, group := range groups {
		scan := scans[i]
		source := fakeoutSourceRow{Name: patternMarketNames[group.Market], TF: group.TF, Symbols: scan.Symbols, Note: scan.Note}
		if errs[i] != nil {
			if source.Note == "" {
				source.Note = "읽기 실패"
			}
		} else {
			source.ReadAt = scan.ReadAt.In(kst).Format("01-02 15:04:05") + " KST"
		}
		for _, row := range scan.Rows {
			if row, ok := filter.match(row); ok {
				page.Rows = append(page.Rows, row)
				source.Signals++
			}
		}
		page.Sources = append(page.Sources, source)
		for _, f := range scan.Failures {
			page.Failures = append(page.Failures, patternFailureRow{f.Symbol, patternMarketNames[f.Market], f.TF, f.Reason,
				chartLink(f.Market, f.Symbol, f.TF)})
		}
	}
	sort.SliceStable(page.Rows, func(i, j int) bool {
		a, b := page.Rows[i], page.Rows[j]
		if !a.At.Equal(b.At) {
			return a.At.After(b.At)
		}
		if a.Market != b.Market {
			return a.Market < b.Market
		}
		if a.Symbol != b.Symbol {
			return a.Symbol < b.Symbol
		}
		if a.TF != b.TF {
			return a.TF < b.TF
		}
		return a.DirectionKey > b.DirectionKey
	})
	page.Total = len(page.Rows)
	page.Rows = page.Rows[:min(page.Total, fakeoutListRows)]
	return page
}

func (s server) fakeoutsPage(w http.ResponseWriter, r *http.Request) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	filter, ok := parseFakeoutFilter(query)
	if err != nil || !ok {
		http.NotFound(w, r)
		return
	}
	var groups []patternGroup
	for _, g := range patternGroups {
		if (filter.Market == "" || filter.Market == g.Market) && (filter.TF == "" || filter.TF == g.TF) {
			groups = append(groups, g)
		}
	}
	scans := make([]fakeoutScan, len(groups))
	errs := make([]error, len(groups))
	var wg sync.WaitGroup
	for i, group := range groups {
		wg.Go(func() { scans[i], errs[i] = s.scanFakeouts(r.Context(), group) })
	}
	wg.Wait()
	if r.Context().Err() != nil {
		return
	}
	s.render(w, r, "fakeouts-page", newFakeoutsPage(filter, groups, scans, errs), http.StatusOK)
}
