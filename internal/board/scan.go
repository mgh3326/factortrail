package board

import (
	"context"
	"log/slog"
	"sync"
)

// scanGroup is one market/timeframe scan unit shared by the zone and pattern
// lists.
type scanGroup struct{ Market, TF string }

type scanFailure struct{ Market, Symbol, TF, Reason string }

type scanResult[T any] struct {
	Items    []T
	Failures []scanFailure
}

// scanUniverse reads every symbol of one group with the shared concurrency
// bound. One symbol's timeout or panic becomes its reason row and never stops
// the other symbols; result order follows the input universe.
func scanUniverse[T any](ctx context.Context, group scanGroup, symbols []scanSymbol, reads chan struct{}, scanOne func(context.Context, scanSymbol) ([]T, string)) scanResult[T] {
	items := make([][]T, len(symbols))
	reasons := make([]string, len(symbols))
	var wg sync.WaitGroup
	for i, symbol := range symbols {
		wg.Go(func() {
			select {
			case reads <- struct{}{}:
				defer func() { <-reads }()
			case <-ctx.Done():
				reasons[i] = "시간 초과로 읽지 못했습니다"
				return
			}
			// Outside net/http's recovery: one symbol's bad data must not end
			// the board process.
			defer func() {
				if v := recover(); v != nil {
					slog.Error("symbol scan failed", "market", group.Market, "symbol", symbol.Symbol, "tf", group.TF, "panic", v)
					items[i], reasons[i] = nil, "계산하지 못했습니다"
				}
			}()
			items[i], reasons[i] = scanOne(ctx, symbol)
		})
	}
	wg.Wait()
	var out scanResult[T]
	for i, symbol := range symbols {
		out.Items = append(out.Items, items[i]...)
		if reasons[i] != "" {
			out.Failures = append(out.Failures, scanFailure{group.Market, symbol.Symbol, group.TF, reasons[i]})
		}
	}
	return out
}
