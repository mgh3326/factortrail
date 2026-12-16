package board

import (
	"context"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"unicode"

	"github.com/mgh3326/factortrail/internal/observe"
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
	choices, notice := s.findSymbols(r.Context(), selected, term)
	// A notice means the run rows are missing from choices: only what they
	// cannot change may redirect.
	crypto := cryptoMarket(selected.Market)
	if exact := exactChoices(choices, term); len(exact) > 0 && (!crypto || len(exact) == 1 && notice == "") {
		http.Redirect(w, r, exact[0].URL, http.StatusSeeOther)
		return
	}
	if len(choices) == 1 && notice == "" {
		http.Redirect(w, r, choices[0].URL, http.StatusSeeOther)
		return
	}
	page := symbolSearchPage{Market: selected.Market, Query: term, Choices: choices, Notice: notice}
	if len(choices) == 0 && looksLikeMarketCode(selected.Market, term) {
		code := autotrader.NormalizeResearchSymbol(selected.Market, term)
		// A kr code is digits, so it cannot be an unread name.
		if notice == "" || selected.Market == "kr" {
			http.Redirect(w, r, selected.url("/symbol", code), http.StatusSeeOther)
			return
		}
		page.Direct = &link{Name: code, URL: selected.url("/symbol", code)}
	}
	s.render(w, r, "symbol-search", page, http.StatusOK)
}

// exactChoices are the choices whose code (or pair, for crypto) is the query.
func exactChoices(choices []symbolChoice, term string) []symbolChoice {
	var exact []symbolChoice
	for _, choice := range choices {
		if strings.EqualFold(choice.Symbol, term) || (choice.Pair != "" && strings.EqualFold(choice.Pair, term)) {
			exact = append(exact, choice)
		}
	}
	return exact
}

func looksLikeSymbolCode(value string) bool {
	return value != "" && strings.IndexFunc(value, func(r rune) bool { return r > unicode.MaxASCII || unicode.IsSpace(r) }) < 0
}

func looksLikeMarketCode(market, value string) bool {
	if !looksLikeSymbolCode(value) || !autotrader.ValidSymbol(strings.ToUpper(value)) {
		return false
	}
	if market == "kr" {
		return strings.Trim(value, "0123456789") == ""
	}
	return true
}

// searchRun is the market's newest run for a name lookup. A request that must
// not wait on scoring takes the cached run, however old, and leaves a refresh
// running behind it; the notice says when there is nothing cached yet.
func (s server) searchRun(ctx context.Context, market string) (autotrader.ScoringRun, string) {
	if !s.defers(ctx) {
		run, _ := s.newestRun(ctx, market)
		return run, ""
	}
	s.latest.refreshIfDue(ctx, market)
	cached := s.latest.snapshot(market)
	observe.CacheUsed(ctx, cached.fetched)
	switch {
	case !cached.fetched.IsZero():
		return cached.run, ""
	case cached.lastErr != nil:
		return cached.run, "점수 회차를 불러올 수 없어 일부 종목이 검색에서 빠졌습니다."
	}
	return cached.run, "점수 회차를 불러오는 중이라 일부 종목이 검색에서 빠졌습니다. 잠시 후 다시 검색해 주세요."
}

// findSymbols returns the matches and, when the run rows could not be searched,
// the reason.
func (s server) findSymbols(ctx context.Context, selected selection, term string) ([]symbolChoice, string) {
	if cryptoMarket(selected.Market) {
		return s.findCryptoSymbols(ctx, term)
	}
	bySymbol := make(map[string][]string)
	run, notice := s.searchRun(ctx, selected.Market)
	for _, rows := range run.Boards {
		for _, row := range rows {
			addSymbolName(bySymbol, row.Symbol, row.Name)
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
	for symbol, aliases := range knownSymbolAliases {
		if selected.Market == "kr" {
			for _, alias := range aliases {
				addSymbolName(bySymbol, symbol, alias)
			}
		}
	}
	needle := strings.ToLower(term)
	choices := make([]symbolChoice, 0)
	for symbol, names := range bySymbol {
		if strings.EqualFold(symbol, term) {
			name := symbol
			if len(names) > 0 {
				name = names[0]
			}
			choices = append(choices, symbolChoice{Symbol: symbol, Name: name, URL: symbolURL(selected.Market, symbol, name)})
			continue
		}
		for _, name := range names {
			if strings.Contains(strings.ToLower(name), needle) {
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
	return choices, notice
}

func addSymbolName(names map[string][]string, symbol, name string) {
	symbol = strings.ToUpper(strings.TrimSpace(symbol))
	name = strings.TrimSpace(name)
	if symbol == "" {
		return
	}
	if _, exists := names[symbol]; !exists {
		names[symbol] = nil
	}
	if name == "" {
		return
	}
	for _, current := range names[symbol] {
		if strings.EqualFold(current, name) {
			return
		}
	}
	names[symbol] = append(names[symbol], name)
}

// knownSymbolAliases supplements names when upstream candidate rows only carry
// their English display name. Keep these explicit and market-specific.
var knownSymbolAliases = map[string][]string{
	"010120": {"LS일렉트릭"},
}
