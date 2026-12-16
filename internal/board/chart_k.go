package board

import (
	"net/http"
	"strings"
)

func (s server) symbolChartK(w http.ResponseWriter, r *http.Request) {
	market, symbol, tf, ok := s.chartRequest(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	view := chartView{
		Title:   symbol + " · KLineChart",
		TF:      tf,
		DataURL: chartDataLink(market, symbol, tf),
	}
	timeframes := []string{"1h", "4h", "1d"}
	for _, next := range timeframes {
		if chartMarketStep(market, next) == 0 {
			continue
		}
		link := strings.Replace(chartLink(market, symbol, next), "/symbol/chart?", "/symbol/chart-k?", 1)
		view.Switch = append(view.Switch, chartSwitch{Label: next, URL: link, Active: next == tf})
	}
	s.render(w, r, "symbol-chart-k", view, http.StatusOK)
}
