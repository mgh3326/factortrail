package board

import (
	"context"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"unicode"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

func (s server) searchSymbol(w http.ResponseWriter, r *http.Request) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	selected, ok := parseSelection(query)
	term := strings.TrimSpace(query.Get("q"))
	if err != nil || !ok || query.Get("market") == "" || term == "" {
		http.NotFound(w, r)
		return
	}
	if looksLikeSymbolCode(term) && autotrader.ValidSymbol(strings.ToUpper(term)) {
		http.Redirect(w, r, selected.url("/symbol", strings.ToUpper(term)), http.StatusSeeOther)
		return
	}
	choices := s.findSymbols(r.Context(), selected, term)
	if len(choices) == 1 {
		http.Redirect(w, r, choices[0].URL, http.StatusSeeOther)
		return
	}
	s.render(w, r, "symbol-search", symbolSearchPage{Market: selected.Market, Query: term, Choices: choices}, http.StatusOK)
}

func looksLikeSymbolCode(value string) bool {
	return value != "" && strings.IndexFunc(value, func(r rune) bool { return r > unicode.MaxASCII || unicode.IsSpace(r) }) < 0
}

func (s server) findSymbols(ctx context.Context, selected selection, term string) []symbolChoice {
	bySymbol := make(map[string][]string)
	if summaries, err := s.source.LatestRun(ctx, selected.Market); err == nil && len(summaries) > 0 {
		if run, err := s.source.Run(ctx, selected.Market, summaries[0].ID); err == nil {
			for _, rows := range run.Boards {
				for _, row := range rows {
					addSymbolName(bySymbol, row.Symbol, row.Name)
				}
			}
		}
	}
	if s.movers != nil && selected.Market == "kr" {
		if data, err := s.movers.ReadMovers(ctx, nowFunc()); err == nil {
			for symbol, name := range data.Names {
				addSymbolName(bySymbol, symbol, name)
			}
			for _, row := range data.Captures {
				addSymbolName(bySymbol, row.Symbol, row.Name)
			}
			for _, row := range data.Listed {
				addSymbolName(bySymbol, row.Symbol, row.Name)
			}
		}
	}
	needle := strings.ToLower(term)
	choices := make([]symbolChoice, 0)
	for symbol, names := range bySymbol {
		for _, name := range names {
			if strings.HasPrefix(strings.ToLower(name), needle) {
				choices = append(choices, symbolChoice{Symbol: symbol, Name: name, URL: symbolURL(selected.Market, symbol, name)})
				break
			}
		}
	}
	sort.Slice(choices, func(i, j int) bool {
		if choices[i].Name == choices[j].Name {
			return choices[i].Symbol < choices[j].Symbol
		}
		return choices[i].Name < choices[j].Name
	})
	return choices
}

func addSymbolName(names map[string][]string, symbol, name string) {
	name = strings.TrimSpace(name)
	if symbol == "" || name == "" {
		return
	}
	for _, current := range names[symbol] {
		if strings.EqualFold(current, name) {
			return
		}
	}
	names[symbol] = append(names[symbol], name)
}
