package board

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
	"github.com/mgh3326/factortrail/internal/riskreward"
	"github.com/mgh3326/factortrail/internal/topdown"
)

// The pending queue (hk 9275) lists closed live trades and decided practice
// records that have neither a journal entry nor a skip.

const (
	pendingDaysStep  = 30
	pendingDaysMax   = 365
	pendingRowLimit  = 500
	pendingPageLimit = 10
	maxPendingForm   = 1 << 20
	pendingUnknown   = "알 수 없음"
)

var pendingSourceLabels = map[string]string{"live": "실거래", "practice": "연습"}

// LiveTradeSource reads AT's closed live trades.
type LiveTradeSource interface {
	RetroTrades(context.Context, *autotrader.RetroTradesParams) (autotrader.Result, error)
}

// WithLiveTrades lets the pending queue list closed live trades.
func WithLiveTrades(source LiveTradeSource) Option {
	return func(s *server) { s.liveTrades = source }
}

// journalPendingStore is a journal store that also holds skips.
type journalPendingStore interface {
	ListTradeJournalSkips(context.Context, string) ([]predictions.TradeJournalSkip, error)
	SaveTradeJournalSkips(context.Context, string, []predictions.TradeJournalRef, bool) error
}

type ownedTopDownReader interface {
	ListOwnedTopDownPractice(context.Context, string) ([]predictions.TopDownPracticeRow, error)
}

// pendingItem is one upstream item with the numbers a journal entry takes from
// it. Key is empty when the upstream gave no usable stable id; Blocked says why the
// numbers alone cannot be recorded.
type pendingItem struct {
	Ref                                         predictions.TradeJournalRef
	Entry                                       predictions.TradeJournalEntry
	Key, Symbol, SourceLabel, SideLabel         string
	OpenedText, ClosedText, EntryText, ExitText string
	QuantityText, ResultText, WriteURL, Blocked string
}

// pendingSection is one source's pending items. Notes say why the list may be
// incomplete; a section with a note never claims there is nothing pending.
type pendingSection struct {
	Title, ResultHeading string
	Days                 int
	Items                []pendingItem
	Notes                []string
}

type pendingSkipped struct {
	Key, SourceLabel, Symbol, OpenedText, SkippedText string
}

type journalPendingPage struct {
	ShowNonEntry         bool
	Days, MoreDays       int
	Error                string
	Loaded               bool
	Sections             []pendingSection
	Skipped              []pendingSkipped
	SkipKeys, RecordKeys []string
}

// pendingDone is what already left the queue: journaled or skipped.
type pendingDone struct {
	journaled, skipped map[predictions.TradeJournalRef]bool
	skips              []predictions.TradeJournalSkip
}

func (d pendingDone) has(ref predictions.TradeJournalRef) bool {
	return d.journaled[ref] || d.skipped[ref]
}

func pendingKey(ref predictions.TradeJournalRef) string {
	if ref.Validate() != nil {
		return ""
	}
	return ref.Source + ":" + ref.Ref
}

func parsePendingKey(key string) (predictions.TradeJournalRef, bool) {
	source, ref, _ := strings.Cut(key, ":")
	item := predictions.TradeJournalRef{Source: source, Ref: ref}
	return item, item.Validate() == nil
}

func parsePendingDays(raw string) (int, bool) {
	if raw == "" {
		return pendingDaysStep, true
	}
	days, err := strconv.Atoi(raw)
	return days, err == nil && days >= pendingDaysStep && days <= pendingDaysMax
}

func pendingURL(days int) string {
	return "/journal/pending?days=" + strconv.Itoa(days)
}

func (s server) pendingDone(ctx context.Context, owner string) (pendingDone, error) {
	done := pendingDone{journaled: map[predictions.TradeJournalRef]bool{}, skipped: map[predictions.TradeJournalRef]bool{}}
	store, ok := s.journal.(journalPendingStore)
	if !ok {
		return done, errors.New("journal store holds no skips")
	}
	entries, err := s.journal.ListTradeJournalEntries(ctx, owner)
	if err != nil {
		return done, err
	}
	for _, e := range entries {
		if e.SourceRef != "" {
			done.journaled[predictions.TradeJournalRef{Source: e.Source, Ref: e.SourceRef}] = true
		}
	}
	done.skips, err = store.ListTradeJournalSkips(ctx, owner)
	if err != nil {
		return done, err
	}
	for _, skip := range done.skips {
		done.skipped[skip.TradeJournalRef] = true
	}
	return done, nil
}

// liveTradeRow is the part of a retro_trades row the journal takes. The pinned
// retro/v1 contract has no stop; InitialStop is read if a row carries one.
type liveTradeRow struct {
	TradeRef         *string    `json:"trade_ref"`
	Symbol           *string    `json:"symbol"`
	Market           *string    `json:"market"`
	Side             *string    `json:"side"`
	EntryAt          *time.Time `json:"entry_at"`
	ExitAt           *time.Time `json:"exit_at"`
	Quantity         *string    `json:"quantity"`
	EntryPrice       *string    `json:"entry_price"`
	ExitPrice        *string    `json:"exit_price"`
	InitialStop      *string    `json:"initial_stop"`
	Currency         *string    `json:"currency"`
	RealizedAmount   *string    `json:"realized_amount"`
	RealizedCurrency *string    `json:"realized_currency"`
	Costs            *struct {
		Recorded *struct {
			Fee            *string `json:"fee"`
			Tax            *string `json:"tax"`
			Currency       *string `json:"currency"`
			FeeIncludesTax *bool   `json:"fee_includes_tax"`
		} `json:"recorded"`
	} `json:"costs"`
}

type liveTradePage struct {
	Data       *[]liveTradeRow `json:"data"`
	Total      *int            `json:"total"`
	Truncated  bool            `json:"truncated"`
	NextCursor *string         `json:"next_cursor"`
	Unknowns   []struct {
		Field string `json:"field"`
	} `json:"unknowns"`
}

func orUnknown(s string) string {
	if s == "" {
		return pendingUnknown
	}
	return s
}

// readLiveTrades reads every page of the window ending today in KST. A note
// reports a failed or incomplete read.
func (s server) readLiveTrades(ctx context.Context, days int, now time.Time) ([]liveTradeRow, []string) {
	if s.liveTrades == nil {
		return nil, []string{"실거래 조회가 설정되어 있지 않아 실거래 항목을 확인할 수 없습니다."}
	}
	y, m, d := now.In(kst).Date()
	to := time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	limit := pendingRowLimit
	params := autotrader.RetroTradesParams{
		From: openapi_types.Date{Time: to.AddDate(0, 0, -(days - 1))}, To: openapi_types.Date{Time: to}, Limit: &limit,
	}
	const failed = "실거래 조회에 실패해 실거래 항목을 확인할 수 없습니다. 잠시 뒤 다시 여세요."
	const partial = "실거래 조회 결과가 완전하지 않습니다. 보이지 않는 항목이 있을 수 있습니다."
	var rows []liveTradeRow
	incomplete := false
	for read := 1; ; read++ {
		query := params
		result, err := s.liveTrades.RetroTrades(ctx, &query)
		if err != nil {
			return rows, []string{failed}
		}
		raw, err := json.Marshal(result)
		if err != nil {
			return rows, []string{failed}
		}
		var page liveTradePage
		if err := json.Unmarshal(raw, &page); err != nil || page.Data == nil {
			return rows, []string{failed}
		}
		rows = append(rows, *page.Data...)
		incomplete = incomplete || page.Total == nil
		for _, u := range page.Unknowns {
			incomplete = incomplete || u.Field == "data"
		}
		next := deref(page.NextCursor)
		if next == "" {
			incomplete = incomplete || page.Truncated
			break
		}
		if read == pendingPageLimit {
			incomplete = true
			break
		}
		params.Cursor = &next
	}
	if incomplete {
		return rows, []string{partial}
	}
	return rows, nil
}

func livePendingItem(owner string, row liveTradeRow) pendingItem {
	ref := predictions.TradeJournalRef{Source: "live", Ref: deref(row.TradeRef)}
	entry := predictions.TradeJournalEntry{
		OwnerEmail: owner, Source: ref.Source, SourceRef: ref.Ref, ReviewState: "draft", Fee: "0", CostUnknown: true,
		Symbol: deref(row.Symbol), Market: map[string]string{"kr": "kr", "us": "us", "crypto": "upbit"}[deref(row.Market)],
		Side:       map[string]string{"buy": "long", "long": "long", "sell": "short", "short": "short"}[deref(row.Side)],
		EntryPrice: deref(row.EntryPrice), ExitPrice: deref(row.ExitPrice),
		Quantity: deref(row.Quantity), Currency: deref(row.Currency),
	}
	if row.EntryAt != nil {
		entry.OpenedAt = row.EntryAt.UTC()
	}
	if row.ExitAt != nil {
		closed := row.ExitAt.UTC()
		entry.ClosedAt = &closed
	}
	// A stop that is not on the loss side of the entry is no stop.
	if stop := deref(row.InitialStop); stop != "" {
		if _, reason := riskreward.RealisedR(entry.EntryPrice, stop, entry.EntryPrice, entry.Side); reason == "" {
			entry.InitialStop = stop
		}
	}
	// The journal has one currency. A result or cost in another one (a US
	// trade's KRW result) is not stored as if it were in the price currency.
	if entry.Currency != "" && deref(row.RealizedCurrency) == entry.Currency {
		entry.PnL = deref(row.RealizedAmount)
	}
	if entry.Currency != "" && row.Costs != nil && row.Costs.Recorded != nil && deref(row.Costs.Recorded.Currency) == entry.Currency {
		cost := row.Costs.Recorded
		// A tax outside the fee counts even when the fee is zero or absent.
		total := new(big.Rat)
		fee, feeOK := topdown.ExactPrice(deref(cost.Fee))
		feeOK = feeOK && fee.Sign() >= 0
		taxKnown := cost.FeeIncludesTax != nil && *cost.FeeIncludesTax
		if feeOK {
			total.Add(total, fee)
		}
		if cost.FeeIncludesTax != nil && !*cost.FeeIncludesTax {
			if tax, ok := topdown.ExactPrice(deref(cost.Tax)); ok && tax.Sign() >= 0 {
				total.Add(total, tax)
				taxKnown = true
			}
		}
		entry.Fee = topdown.ExactDecimal(total)
		entry.CostUnknown = !feeOK || !taxKnown
	}
	item := pendingItem{
		Ref: ref, Entry: entry, Key: pendingKey(ref), Symbol: orUnknown(entry.Symbol), SourceLabel: pendingSourceLabels["live"],
		SideLabel: orUnknown(journalSideLabels[entry.Side]), OpenedText: pendingUnknown, ClosedText: pendingUnknown,
		EntryText: orUnknown(entry.EntryPrice), ExitText: orUnknown(entry.ExitPrice),
		QuantityText: orUnknown(entry.Quantity), ResultText: pendingUnknown,
	}
	if row.EntryAt != nil {
		item.OpenedText = practiceTime(*row.EntryAt)
	}
	if row.ExitAt != nil {
		item.ClosedText = practiceTime(*row.ExitAt)
	}
	if amount := deref(row.RealizedAmount); amount != "" {
		item.ResultText = strings.TrimSpace(amount + " " + deref(row.RealizedCurrency))
	}
	switch {
	case item.Key == "":
		item.Blocked = "식별자가 없어 처리할 수 없습니다."
	case entry.Validate(nil) != nil:
		item.Blocked = "필요한 값이 없어 숫자만 기록할 수 없습니다."
	}
	return item
}

// practicePendingItem takes the numbers of a decided outcome. A plan that was
// left in two parts gets the average exit price that gives the same R.
func practicePendingItem(owner string, row predictions.TopDownPracticeRow, out topDownOutcome) pendingItem {
	ref := predictions.TradeJournalRef{Source: "practice", Ref: strconv.FormatInt(row.ID, 10)}
	entry := predictions.TradeJournalEntry{
		OwnerEmail: owner, Source: ref.Source, SourceRef: ref.Ref, ReviewState: "draft", Fee: "0",
		Market: row.Market, Symbol: row.Symbol, Side: map[string]string{"bull": "long", "bear": "short"}[row.Direction],
		EntryPrice: row.Entry, InitialStop: row.Stop, Currency: storedPatternCurrency(row.Market, row.Symbol),
		Criterion: row.Criterion,
	}
	for _, target := range []string{row.Target, row.Target2} {
		if target != "" {
			entry.Targets = append(entry.Targets, target)
		}
	}
	item := pendingItem{
		Ref: ref, Key: pendingKey(ref), Symbol: row.Symbol, SourceLabel: pendingSourceLabels["practice"],
		SideLabel: orUnknown(journalSideLabels[entry.Side]), OpenedText: "—", ClosedText: "—",
		EntryText: "—", ExitText: "—", QuantityText: "—", ResultText: "미진입",
	}
	if !out.Event.At.IsZero() {
		item.ClosedText = practiceTime(out.Event.At)
	}
	if !out.EntryFilled {
		item.Entry = entry
		item.Blocked = "진입하지 않아 숫자만 기록할 수 없습니다."
		return item
	}
	entry.EntryPrice, entry.OpenedAt = out.EntryPrice, out.EntryAt.UTC()
	closed := out.Event.At.UTC()
	entry.ClosedAt = &closed
	fill, fillOK := topdown.ExactPrice(out.EntryPrice)
	stop, stopOK := topdown.ExactPrice(row.Stop)
	if fillOK && stopOK && out.exactR != nil {
		move := new(big.Rat).Mul(out.exactR, new(big.Rat).Abs(new(big.Rat).Sub(fill, stop)))
		if entry.Side == "short" {
			move.Neg(move)
		}
		entry.ExitPrice = topdown.ExactDecimal(move.Add(move, fill))
	}
	item.Entry = entry
	item.OpenedText, item.EntryText, item.ExitText = practiceTime(out.EntryAt), out.EntryPrice, orUnknown(entry.ExitPrice)
	item.ResultText = orUnknown(out.R)
	if out.R != "" {
		item.ResultText += "R"
	}
	if entry.ExitPrice == "" || entry.Validate(nil) != nil {
		item.Blocked = "필요한 값이 없어 숫자만 기록할 수 없습니다."
	}
	return item
}

// readPractice returns the decided, not yet handled practice records that want
// accepts, and every row read, keyed by ref.
func (s server) readPractice(ctx context.Context, owner string, now time.Time, done pendingDone,
	want func(predictions.TradeJournalRef) bool) ([]pendingItem, map[string]predictions.TopDownPracticeRow, []string) {
	reader, ok := s.practice.(ownedTopDownReader)
	if !ok {
		return nil, nil, []string{"연습 기록 저장소가 설정되어 있지 않아 연습 항목을 확인할 수 없습니다."}
	}
	rows, err := reader.ListOwnedTopDownPractice(ctx, owner)
	if err != nil {
		return nil, nil, []string{"연습 기록을 불러오지 못해 연습 항목을 확인할 수 없습니다."}
	}
	all := make(map[string]predictions.TopDownPracticeRow, len(rows))
	latest := map[[3]string][]chartBar{}
	var items []pendingItem
	unknown := 0
	for _, row := range rows {
		ref := predictions.TradeJournalRef{Source: "practice", Ref: strconv.FormatInt(row.ID, 10)}
		all[ref.Ref] = row
		if done.has(ref) || !want(ref) {
			continue
		}
		if !s.chartAvailable(row.Market) {
			unknown++
			continue
		}
		key := [3]string{row.Market, row.Symbol, row.TriggerTF}
		bars, ok := latest[key]
		if !ok {
			bars = s.topDownInput(ctx, row.Market, row.Symbol, row.TriggerTF, now).bars
			latest[key] = bars
		}
		if _, ok := topdown.BarAt(bars, row.TriggerAt); !ok {
			bars = s.practiceHistory(ctx, predictions.PracticeRow{Market: row.Market, Symbol: row.Symbol,
				TF: row.TriggerTF, CursorAt: row.TriggerAt, Deadline: row.Deadline}, now)
		}
		out := observeTopDown(row, bars, now, true)
		switch out.Event.Key {
		case "not_entered", "stopped", "tp1_then_stop", "tp1_then_tp2", "deadline_exit":
			items = append(items, practicePendingItem(owner, row, out))
		case "pending":
			// A market that never closes has every bar of an ended window.
			if (row.Market == "binance" || row.Market == "upbit") && !topdown.ObservationEnd(row).After(now) {
				unknown++
			}
		default:
			unknown++
		}
	}
	if unknown > 0 {
		return items, all, []string{fmt.Sprintf("연습 기록 %d건은 봉 자료를 확인할 수 없어 결과를 알 수 없습니다.", unknown)}
	}
	return items, all, nil
}

func (s server) pendingPage(ctx context.Context, owner string, days int) (journalPendingPage, int) {
	page := journalPendingPage{Days: days}
	_, page.ShowNonEntry = s.journal.(journalNonEntryStore)
	if days < pendingDaysMax {
		page.MoreDays = min(days+pendingDaysStep, pendingDaysMax)
	}
	done, err := s.pendingDone(ctx, owner)
	if err != nil {
		page.Error = "일지와 건너뛰기 기록을 불러오지 못해 작성 대기 항목을 확인할 수 없습니다."
		return page, http.StatusServiceUnavailable
	}
	page.Loaded = true
	now := nowFunc()

	live := pendingSection{Title: "실거래", ResultHeading: "손익", Days: days}
	rows, notes := s.readLiveTrades(ctx, days, now)
	live.Notes = notes
	liveRows, seen := map[string]pendingItem{}, map[predictions.TradeJournalRef]bool{}
	for _, row := range rows {
		item := livePendingItem(owner, row)
		if item.Key != "" {
			if seen[item.Ref] {
				continue
			}
			seen[item.Ref] = true
			liveRows[item.Ref.Ref] = item
		}
		if !done.has(item.Ref) {
			live.Items = append(live.Items, item)
		}
	}

	practice := pendingSection{Title: "연습", ResultHeading: "R", Days: days}
	var practiceRows map[string]predictions.TopDownPracticeRow
	practice.Items, practiceRows, practice.Notes = s.readPractice(ctx, owner, now, done,
		func(predictions.TradeJournalRef) bool { return true })

	for _, section := range []*pendingSection{&live, &practice} {
		for i := range section.Items {
			item := &section.Items[i]
			if item.Key == "" {
				continue
			}
			item.WriteURL = "/journal/new?" + url.Values{"pending": {item.Key}, "days": {strconv.Itoa(days)}}.Encode()
			page.SkipKeys = append(page.SkipKeys, item.Key)
			if item.Blocked == "" {
				page.RecordKeys = append(page.RecordKeys, item.Key)
			}
		}
	}
	page.Sections = []pendingSection{live, practice}

	for _, skip := range done.skips {
		view := pendingSkipped{Key: pendingKey(skip.TradeJournalRef), SourceLabel: pendingSourceLabels[skip.Source],
			Symbol: skip.Ref, OpenedText: "—", SkippedText: practiceTime(skip.SavedAt)}
		if item, ok := liveRows[skip.Ref]; ok && skip.Source == "live" {
			view.Symbol, view.OpenedText = item.Symbol, item.OpenedText
		}
		if row, ok := practiceRows[skip.Ref]; ok && skip.Source == "practice" {
			view.Symbol, view.OpenedText = row.Symbol, practiceTime(row.TriggerAt)
		}
		page.Skipped = append(page.Skipped, view)
	}
	return page, http.StatusOK
}

// findPending reads the wanted items that are still pending. notes reports
// upstream reads that failed or were incomplete.
func (s server) findPending(ctx context.Context, owner string, days int, wanted map[predictions.TradeJournalRef]bool) (map[predictions.TradeJournalRef]pendingItem, []string, error) {
	done, err := s.pendingDone(ctx, owner)
	if err != nil {
		return nil, nil, err
	}
	needLive, needPractice := false, false
	for ref := range wanted {
		needLive = needLive || ref.Source == "live"
		needPractice = needPractice || ref.Source == "practice"
	}
	now := nowFunc()
	found := map[predictions.TradeJournalRef]pendingItem{}
	var notes []string
	if needLive {
		rows, live := s.readLiveTrades(ctx, days, now)
		notes = append(notes, live...)
		for _, row := range rows {
			item := livePendingItem(owner, row)
			if wanted[item.Ref] && !done.has(item.Ref) {
				found[item.Ref] = item
			}
		}
	}
	if needPractice {
		items, _, practice := s.readPractice(ctx, owner, now, done,
			func(ref predictions.TradeJournalRef) bool { return wanted[ref] })
		notes = append(notes, practice...)
		for _, item := range items {
			found[item.Ref] = item
		}
	}
	return found, notes, nil
}

func (s server) journalPending(w http.ResponseWriter, r *http.Request) {
	owner, ok := s.journalOwner(w, r)
	if !ok {
		return
	}
	days, ok := parsePendingDays(r.URL.Query().Get("days"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "same-origin")
	page, status := s.pendingPage(r.Context(), owner, days)
	s.render(w, r, "journal-pending", page, status)
}

// journalPendingAct skips, restores or records the listed items. A record
// takes its numbers from a fresh upstream read, never from the form.
func (s server) journalPendingAct(w http.ResponseWriter, r *http.Request) {
	owner, ok := s.journalOwner(w, r)
	if !ok {
		return
	}
	if !sameOrigin(r) {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "same-origin")
	r.Body = http.MaxBytesReader(w, r.Body, maxPendingForm)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "잘못된 요청입니다.", http.StatusBadRequest)
		return
	}
	days, ok := parsePendingDays(r.PostForm.Get("days"))
	action := r.PostForm.Get("action")
	if !ok || (action != "skip" && action != "undo" && action != "record") {
		http.Error(w, "잘못된 요청입니다.", http.StatusBadRequest)
		return
	}
	var refs []predictions.TradeJournalRef
	wanted := map[predictions.TradeJournalRef]bool{}
	for _, key := range r.PostForm["item"] {
		ref, ok := parsePendingKey(key)
		if !ok {
			http.Error(w, "잘못된 요청입니다.", http.StatusBadRequest)
			return
		}
		if !wanted[ref] {
			wanted[ref] = true
			refs = append(refs, ref)
		}
	}
	fail := func(message string, status int) {
		page, _ := s.pendingPage(r.Context(), owner, days)
		page.Error = message
		s.render(w, r, "journal-pending", page, status)
	}
	if action != "record" {
		store, ok := s.journal.(journalPendingStore)
		if !ok {
			http.NotFound(w, r)
			return
		}
		if err := store.SaveTradeJournalSkips(r.Context(), owner, refs, action == "skip"); err != nil {
			fail("건너뛰기 기록을 저장하지 못했습니다.", http.StatusServiceUnavailable)
			return
		}
		http.Redirect(w, r, pendingURL(days), http.StatusSeeOther)
		return
	}
	found, notes, err := s.findPending(r.Context(), owner, days, wanted)
	if err != nil {
		fail("일지와 건너뛰기 기록을 불러오지 못해 기록하지 않았습니다.", http.StatusServiceUnavailable)
		return
	}
	saved, missed, broken := 0, 0, false
	for _, ref := range refs {
		item, ok := found[ref]
		if !ok || item.Blocked != "" {
			missed++
			continue
		}
		_, err := s.journal.SaveTradeJournalEntry(r.Context(), item.Entry)
		switch {
		case err == nil:
			saved++
		case errors.Is(err, predictions.ErrTradeJournalDuplicate):
			missed++
		default:
			_, status := journalErrorStatus(err)
			broken = broken || status == http.StatusServiceUnavailable
			missed++
		}
	}
	if missed == 0 {
		http.Redirect(w, r, pendingURL(days), http.StatusSeeOther)
		return
	}
	status := http.StatusConflict
	if broken || len(notes) > 0 {
		status = http.StatusServiceUnavailable
	}
	fail(fmt.Sprintf("%d건을 기록했고 %d건은 기록하지 못했습니다. 이미 처리했거나, 값을 확인할 수 없거나, 저장에 실패한 항목입니다.", saved, missed), status)
}

// journalPrefill renders the new-entry form filled from one pending item.
func (s server) journalPrefill(w http.ResponseWriter, r *http.Request, owner, key string) {
	ref, ok := parsePendingKey(key)
	days, daysOK := parsePendingDays(r.URL.Query().Get("days"))
	if !ok || !daysOK {
		http.NotFound(w, r)
		return
	}
	found, notes, err := s.findPending(r.Context(), owner, days, map[predictions.TradeJournalRef]bool{ref: true})
	if err != nil {
		s.render(w, r, "error", "일지와 건너뛰기 기록을 불러오지 못했습니다.", http.StatusServiceUnavailable)
		return
	}
	item, ok := found[ref]
	if !ok {
		if len(notes) > 0 {
			s.render(w, r, "error", strings.Join(notes, " "), http.StatusServiceUnavailable)
			return
		}
		s.render(w, r, "error", "작성 대기 항목이 아닙니다. 이미 처리했거나 조회 범위를 벗어났습니다.", http.StatusNotFound)
		return
	}
	tags, tagErr := s.journal.ListTradeJournalTags(r.Context(), owner)
	entry := item.Entry
	pause, pauseErr := s.loadJournalPause(r.Context(), owner)
	page := journalFormPage{Title: "거래 일지 작성", Pause: pause,
		Form: s.journalForm(r.Context(), "/journal/new", "저장", entry, journalInputFromEntry(entry), tags)}
	if pauseErr != nil {
		page.PauseError = journalPauseLoadError
	}
	page.Form.Pending = key
	chart := s.journalChart(r.Context(), owner, entry, r.URL.Query().Get("tf"), nowFunc())
	page.Chart = &chart
	if entry.InitialStop == "" {
		page.Note = "원본 기록에 최초 손절가가 없습니다. R 계산에 필요하므로 직접 입력하세요."
	}
	status := http.StatusOK
	if tagErr != nil {
		page.Error = "태그를 불러오지 못했습니다."
		status = http.StatusServiceUnavailable
	}
	s.render(w, r, "journal-form", page, status)
}
