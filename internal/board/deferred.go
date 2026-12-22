package board

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
	"golang.org/x/sync/errgroup"
)

// Deferred scoring (hk 9184): a page request never waits on a scoring call.
// The symbol page answers with a shell and reads each scoring-derived section
// as its own htmx fragment; the symbol search reads the cached run.

// WithDeferredScoring turns deferred scoring on and shares one run cache across
// the board. Without it every page is rendered whole, with its reads inline.
func WithDeferredScoring() Option {
	return func(s *server) { s.deferred = true }
}

type wholePageKey struct{}

// wholePage marks a request whose reader cannot run fragments (the page text
// tool), so the page is rendered whole even with deferred scoring.
func wholePage(ctx context.Context) context.Context {
	return context.WithValue(ctx, wholePageKey{}, true)
}

// defers reports whether this request must not wait on scoring.
func (s server) defers(ctx context.Context) bool {
	return s.deferred && ctx.Value(wholePageKey{}) == nil
}

// boardHandler is the board with its warm-up.
type boardHandler struct {
	http.HandlerFunc
	board server
}

// WarmScoring starts one background read of every market's newest run, so the
// first search after a start has rows to search. It does not wait for them.
func (h boardHandler) WarmScoring() {
	if !h.board.deferred {
		return
	}
	for _, market := range []string{"kr", "us", "upbit", "binance"} {
		h.board.latest.refreshIfDue(context.Background(), market)
	}
}

// fragmentSlot is a section of the symbol page that loads on its own.
type fragmentSlot struct{ ID, URL, Label string }

// fragmentFailure is what a section shows when its scoring read failed.
type fragmentFailure struct{ ID, Label, Message string }

var errNotOnBoard = errors.New("symbol is not on the selected board")

// symbolRequest is a validated symbol page query.
type symbolRequest struct {
	query             url.Values
	selected          selection
	symbol, detailURL string
	detail            bool
	rowKindExplicit   bool
}

func parseSymbolRequest(r *http.Request) (symbolRequest, bool) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	selected, ok := parseSelection(query)
	symbol := query.Get("symbol")
	if err != nil || !ok || query.Get("market") == "" || !autotrader.ValidSymbol(symbol) {
		return symbolRequest{}, false
	}
	return symbolRequest{
		query: query, selected: selected, symbol: symbol,
		detail:          query.Get("detail") == "retro" || query.Get("price_mode") == "retro",
		detailURL:       selected.url("/symbol", symbol) + "&detail=retro",
		rowKindExplicit: query.Get("row_kind") != "",
	}, true
}

func (req symbolRequest) retro() bool { return req.query.Get("price_mode") == "retro" }

func (req symbolRequest) slot(id, path, label string) *fragmentSlot {
	return &fragmentSlot{ID: id, URL: path + "?" + req.query.Encode(), Label: label}
}

// latestPrices is the price section of the latest view: a button, or an
// automatic read on the retrospective detail view.
func (s server) latestPrices(req symbolRequest) *priceMinutes {
	market := req.selected.Market
	view := &priceMinutes{Market: market, LatestURL: req.selected.url("/symbol", req.symbol), ReadURL: req.selected.url("/symbol/prices", req.symbol)}
	view.CanRefresh = s.latestMinutes != nil && (market == "kr" || market == "us")
	view.Pending = view.CanRefresh
	view.AutoRead = req.detail
	if !view.CanRefresh {
		view.Status = autotrader.LatestUnsupported
	}
	return view
}

// symbolPageData is what the symbol page templates read; the whole page, the
// shell and the fragments share it.
type symbolPageData struct {
	selection
	Run                   *autotrader.ScoringRun
	Row                   autotrader.ScoringRow
	Factors               []factorGroup
	DataUse               []dataUseItem
	RSI                   []liveRSIValue
	RSIError              string
	Poll                  bool
	Request               bool
	Symbol                string
	Name, Back, DetailURL string
	Detail                bool
	Timeline              *timelineSection
	Prices                *priceMinutes
	Swing                 *swingSection
	Context               latestContextView
	First                 firstScreen
	// The shell's sections that load on their own; nil when the shell already
	// holds them.
	FirstSlot, SummarySlot, PricesSlot, ResearchSlot, TimelineSlot, EvidenceSlot *fragmentSlot
	LiveRSI                                                                      bool
}

// pinnedSymbol is one stored run with the selected row of the symbol.
type pinnedSymbol struct {
	run      autotrader.ScoringRun
	row      autotrader.ScoringRow
	selected selection
	name     string
}

func (p pinnedSymbol) symbolRun() *symbolRun {
	return &symbolRun{run: p.run, board: p.selected.Board, row: p.row}
}

// readPinned reads the pinned run and finds the symbol's row on the selected
// board. With factors it also reads the run-level factor provenance, at the
// same time as the symbol.
func (s server) readPinned(ctx context.Context, req symbolRequest, factors bool) (pinnedSymbol, error) {
	selected := req.selected
	var run autotrader.ScoringRun
	var evidence map[string]autotrader.FactorValidation
	group, groupCtx := errgroup.WithContext(ctx)
	group.Go(func() (err error) {
		run, err = s.symbolRun(groupCtx, selected.Market, selected.RunID, req.symbol)
		return err
	})
	if factors {
		group.Go(func() error {
			// Unknown provenance stays unknown; it does not fail the section.
			evidence, _ = s.factorValidation(ctx, selected.Market, selected.RunID)
			return nil
		})
	}
	if err := group.Wait(); err != nil {
		return pinnedSymbol{}, err
	}
	if len(run.FactorValidation) == 0 && len(evidence) != 0 {
		run.FactorValidation = evidence
	}
	selected.RowKind = effectiveRowKind(selected.RowKind)
	row, ok := selectRow(run, selected.Board, req.symbol, selected.RowKind, req.rowKindExplicit)
	if !ok {
		return pinnedSymbol{}, errNotOnBoard
	}
	selected.RowKind = effectiveRowKind(row.RowKind)
	name := run.Name
	if name == "" {
		name = row.Name
	}
	return pinnedSymbol{run: run, row: row, selected: selected, name: name}, nil
}

// selectRow is the symbol's row on board with rowKind. A buy page that did not
// name a row kind falls back to the add-on row.
func selectRow(run autotrader.ScoringRun, board, symbol, rowKind string, explicit bool) (autotrader.ScoringRow, bool) {
	if !applies(run, board) {
		return autotrader.ScoringRow{}, false
	}
	var fallback *autotrader.ScoringRow
	for i := range run.Boards[board] {
		row := &run.Boards[board][i]
		if row.Symbol != symbol {
			continue
		}
		if effectiveRowKind(row.RowKind) == rowKind {
			return *row, true
		}
		if !explicit && board == "buy" && effectiveRowKind(row.RowKind) == "add_on" {
			fallback = row
		}
	}
	if fallback != nil {
		return *fallback, true
	}
	return autotrader.ScoringRow{}, false
}

// symbolShell answers the symbol page without a scoring call. The chart, the
// live RSI and the price button need none; every other section is a slot.
func (s server) symbolShell(w http.ResponseWriter, r *http.Request, req symbolRequest) {
	market, symbol := req.selected.Market, req.symbol
	data := symbolPageData{
		selection: req.selected, Symbol: symbol, Name: req.query.Get("name"),
		Back: req.selected.url("/", ""), DetailURL: req.detailURL, Detail: req.detail,
		FirstSlot: req.slot("symbol-first-screen", "/symbol/first-screen", "요약 근거"),
	}
	pricesSlot := &fragmentSlot{ID: "symbol-prices", Label: "가격 및 분봉"}
	researchSlot := &fragmentSlot{ID: "research-context", Label: "리서치 컨텍스트"}
	if req.selected.RunID == "" {
		if req.detail {
			data.PricesSlot, data.ResearchSlot = pricesSlot, researchSlot
		} else {
			data.Prices = s.latestPrices(req)
			data.Context = s.latestContextFor(r.Context(), market, symbol, time.Time{}, false)
			data.Context.ShouldRead = false
			data.Prices.AwaitBaseline, data.Context.AwaitBaseline = true, true
		}
		s.render(w, r, "symbol-latest", data, http.StatusOK)
		return
	}
	retro := req.retro()
	hasPrices := s.latestMinutes != nil || s.storedMinutes != nil || retro
	if hasPrices {
		if retro || req.detail {
			data.PricesSlot = pricesSlot
		} else {
			data.Prices = s.symbolPrices(r.Context(), req.selected, autotrader.ScoringRun{}, symbol, req.query)
			data.Prices.AwaitBaseline = true
		}
	}
	// The research context is cut off at the run's own cutoff, so it waits for
	// the run.
	data.ResearchSlot = researchSlot
	if !retro && (!hasPrices || s.rsi != nil) {
		data.RSI, _, data.RSIError = s.liveRSIData(r.Context(), market, symbol, nowFunc())
		data.Request = req.detail && s.requests.client != nil && s.sessions != nil && data.RSIError == ""
		data.Poll = req.detail && (liveRSIPoll(data.RSI) || data.Request)
		data.LiveRSI = !hasPrices || len(data.RSI) != 0 || data.RSIError != ""
	}
	data.SummarySlot = req.slot("symbol-summary", "/symbol/run", "저장 점수")
	data.EvidenceSlot = req.slot("symbol-evidence", "/symbol/evidence", "점수 근거")
	if req.detail {
		data.TimelineSlot = req.slot("symbol-timeline-slot", "/symbol/timeline", "시간축")
	}
	s.render(w, r, "symbol", data, http.StatusOK)
}

// firstFragment is the first screen with the sections that compare against its
// baseline, swapped out of band.
type firstFragment struct {
	First   firstScreen
	Failure *fragmentFailure
	Prices  *priceMinutes
	Context *latestContextView
}

func (s server) symbolFirstScreen(w http.ResponseWriter, r *http.Request) {
	req, ok := parseSymbolRequest(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	ctx, market, symbol := r.Context(), req.selected.Market, req.symbol
	if req.selected.RunID == "" {
		prices := s.latestPrices(req)
		research := s.latestContextFor(ctx, market, symbol, time.Time{}, false)
		research.ShouldRead = req.detail && research.ShouldRead
		first := s.firstScreenFor(ctx, market, symbol, nil, research, prices, req.detail, false)
		s.renderFirst(w, r, req, firstFragment{First: first, Prices: prices, Context: &research}, http.StatusOK)
		return
	}
	hasPrices := s.latestMinutes != nil || s.storedMinutes != nil || req.retro()
	pinned, err := s.readPinned(ctx, req, false)
	if err != nil {
		status, message := scoringFailure(err)
		fragment := firstFragment{Failure: &fragmentFailure{ID: "symbol-first-screen", Label: "요약 근거", Message: message}}
		// Without the run there is no cutoff: nothing cut off at it is read.
		if hasPrices {
			fragment.Prices = s.latestPrices(req)
			fragment.Prices.HasRun, fragment.Prices.AutoRead = true, req.detail
			if req.retro() {
				fragment.Prices.Retro, fragment.Prices.CanRefresh, fragment.Prices.Pending = true, false, false
				fragment.Prices.Status = autotrader.LatestProviderError
			}
		}
		fragment.Context = &latestContextView{Market: market, Symbol: symbol, Parts: emptyContextParts(market, "not_confirmed")}
		s.renderFirst(w, r, req, fragment, status)
		return
	}
	var prices *priceMinutes
	if hasPrices {
		prices = s.symbolPrices(ctx, pinned.selected, pinned.run, symbol, req.query)
	}
	research := s.latestContextFor(ctx, market, symbol, pinned.run.CutoffAt, req.retro())
	research.ShouldRead = req.detail && research.ShouldRead
	first := s.firstScreenFor(ctx, market, symbol, pinned.symbolRun(), research, prices, req.detail, req.retro())
	if prices != nil && !prices.Retro {
		prices.AutoRead = req.detail
	}
	s.renderFirst(w, r, req, firstFragment{First: first, Prices: prices, Context: &research}, http.StatusOK)
}

// renderFirst gives the side sections the first screen's baseline and decides
// what of them to swap: the whole section when the shell only holds its slot,
// else only its read button.
func (s server) renderFirst(w http.ResponseWriter, r *http.Request, req symbolRequest, fragment firstFragment, status int) {
	since := fragment.First.since
	if prices := fragment.Prices; prices != nil {
		if !prices.Retro {
			prices.ReadURL = withSince(prices.ReadURL, since)
		}
		if req.detail || req.retro() {
			prices.SectionOOB = true
		} else {
			prices.ButtonOOB = true
		}
	}
	if research := fragment.Context; research != nil {
		if research.ReadURL != "" {
			research.ReadURL, research.RefreshURL = withSince(research.ReadURL, since), withSince(research.RefreshURL, since)
		}
		if req.detail || req.selected.RunID != "" {
			research.SectionOOB = true
		} else {
			research.ButtonOOB = true
		}
	}
	s.render(w, r, "symbol-first-fragment", fragment, status)
}

// scoringFailure is the status and text of a fragment whose scoring read
// failed.
func scoringFailure(err error) (int, string) {
	if errors.Is(err, errNotOnBoard) {
		return http.StatusNotFound, "선택한 회차의 판에 이 종목이 없습니다."
	}
	var call *autotrader.CallError
	if errors.As(err, &call) {
		switch {
		case call.Status == http.StatusNotFound:
			return http.StatusNotFound, "저장된 데이터를 찾을 수 없습니다."
		case call.Code == autotrader.ErrorCodeTimeout:
			return http.StatusGatewayTimeout, "점수 데이터 응답 시간이 초과되었습니다."
		}
	}
	return http.StatusBadGateway, "점수 데이터를 불러올 수 없습니다."
}

// pinnedFragment validates a fragment request of a pinned run and reads it. It
// has answered the request when ok is false.
func (s server) pinnedFragment(w http.ResponseWriter, r *http.Request, id, label string, factors bool) (symbolRequest, pinnedSymbol, bool) {
	req, ok := parseSymbolRequest(r)
	if !ok || req.selected.RunID == "" {
		http.NotFound(w, r)
		return req, pinnedSymbol{}, false
	}
	pinned, err := s.readPinned(r.Context(), req, factors)
	if err != nil {
		status, message := scoringFailure(err)
		s.render(w, r, "symbol-fragment-failed", fragmentFailure{ID: id, Label: label, Message: message}, status)
		return req, pinnedSymbol{}, false
	}
	return req, pinned, true
}

func (req symbolRequest) pageData(pinned pinnedSymbol) symbolPageData {
	return symbolPageData{
		selection: pinned.selected, Run: &pinned.run, Row: pinned.row,
		Symbol: req.symbol, Name: pinned.name, Back: pinned.selected.url("/", ""),
		DetailURL: req.detailURL, Detail: req.detail,
	}
}

func (s server) symbolSummaryFragment(w http.ResponseWriter, r *http.Request) {
	req, pinned, ok := s.pinnedFragment(w, r, "symbol-summary", "저장 점수", true)
	if !ok {
		return
	}
	s.render(w, r, "symbol-summary-fragment", req.pageData(pinned), http.StatusOK)
}

func (s server) symbolEvidenceFragment(w http.ResponseWriter, r *http.Request) {
	req, pinned, ok := s.pinnedFragment(w, r, "symbol-evidence", "점수 근거", true)
	if !ok {
		return
	}
	ctx, market := r.Context(), pinned.selected.Market
	data := req.pageData(pinned)
	data.Factors = factorGroups(pinned.row.Factors)
	data.DataUse = buildDataUse(pinned.run, pinned.row, s.latestStoredTimes(ctx, pinned.run.Market, req.symbol))
	data.First.Plan, _ = s.rowPlan(ctx, market, pinned.symbolRun(), req.detail, req.retro())
	s.render(w, r, "symbol-evidence", data, http.StatusOK)
}

func (s server) symbolTimelineFragment(w http.ResponseWriter, r *http.Request) {
	req, pinned, ok := s.pinnedFragment(w, r, "symbol-timeline-slot", "시간축", false)
	if !ok {
		return
	}
	ctx, market := r.Context(), pinned.selected.Market
	data := req.pageData(pinned)
	var timeline *timelineSection
	var group errgroup.Group
	group.Go(func() error {
		data.Swing = s.swing(ctx, market, req.symbol, pinned.run.CutoffAt)
		return nil
	})
	group.Go(func() error {
		timeline = s.timeline(ctx, market, req.symbol, pinned.run.ScoringRunSummary)
		return nil
	})
	_ = group.Wait()
	data.Timeline = withSwingEntries(timeline, data.Swing)
	s.render(w, r, "symbol-timeline-blocks", data, http.StatusOK)
}
