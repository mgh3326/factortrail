package board

import (
	"context"
	"math/big"
	"sort"

	"github.com/mgh3326/factortrail/internal/chartseries"
)

// PatternUniverseRow is one active stock and the mean traded value of its
// last twenty stored daily bars, as the reader calculated it. Bars is how
// many stored bars went into that mean.
type PatternUniverseRow struct {
	Symbol, Name string
	AverageValue string
	Bars         int
}

// PatternUniverseReader reads the KR/US daily universe inputs. The reader is
// read-only; the liquidity rule itself is selectPatternUniverse so it can be
// tested without a database.
type PatternUniverseReader interface {
	ReadPatternUniverse(context.Context, string) ([]PatternUniverseRow, error)
}

// PatternDailyReader loads the selected equity universe in a single stored-bar read.
type PatternDailyReader interface {
	ReadPatternDaily(context.Context, chartseries.Request, []string) (map[string][]chartseries.Bar, error)
}

type patternDailyBars map[string][]chartseries.Bar

func (bars patternDailyBars) ReadChart(_ context.Context, q chartseries.Request) (chartseries.Result, error) {
	return chartseries.Result{Source: chartseries.Database, Bars: bars[q.Symbol]}, nil
}

// WithPatternUniverse enables the KR/US daily pattern universe.
func WithPatternUniverse(reader PatternUniverseReader) Option {
	return func(s *server) { s.patternUniverse = reader }
}

// scanSymbol is one symbol of a bounded scan universe. Name is empty when the
// universe has no display name.
type scanSymbol struct{ Symbol, Name string }

const patternUniverseBarCount = 20

var patternUniverseRules = map[string]struct {
	threshold string
	cap       int
}{
	"kr": {"3000000000", 600},
	"us": {"50000000", 300},
}

// selectPatternUniverse applies the liquidity rule in exact decimal arithmetic:
// at least twenty stored daily bars, mean traded value at or over the market's
// threshold, ordered by that value descending and capped.
func selectPatternUniverse(rows []PatternUniverseRow, market string) []scanSymbol {
	rule, ok := patternUniverseRules[market]
	if !ok {
		return nil
	}
	threshold, _ := new(big.Rat).SetString(rule.threshold)
	type ranked struct {
		symbol scanSymbol
		value  *big.Rat
	}
	var liquid []ranked
	for _, row := range rows {
		value, ok := exactPrice(row.AverageValue)
		if !ok || row.Bars < patternUniverseBarCount || value.Cmp(threshold) < 0 {
			continue
		}
		liquid = append(liquid, ranked{scanSymbol{Symbol: row.Symbol, Name: row.Name}, value})
	}
	sort.SliceStable(liquid, func(i, j int) bool {
		if order := liquid[i].value.Cmp(liquid[j].value); order != 0 {
			return order > 0
		}
		return liquid[i].symbol.Symbol < liquid[j].symbol.Symbol
	})
	if len(liquid) > rule.cap {
		liquid = liquid[:rule.cap]
	}
	out := make([]scanSymbol, 0, len(liquid))
	for _, row := range liquid {
		out = append(out, row.symbol)
	}
	return out
}
