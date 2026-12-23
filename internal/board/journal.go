package board

import (
	"cmp"
	"context"
	"errors"
	"math/big"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mgh3326/factortrail/internal/auth"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
	"github.com/mgh3326/factortrail/internal/riskreward"
)

const (
	tradeJournalPageSize = 20
	maxJournalForm       = 128 << 10
	journalStopRequired  = "최초 손절가를 입력하세요. R 계산에 필요합니다."
)

type TradeJournalStore interface {
	ListTradeJournalEntries(context.Context, string) ([]predictions.TradeJournalEntry, error)
	GetTradeJournalEntry(context.Context, string, int64) (predictions.TradeJournalEntry, error)
	SaveTradeJournalEntry(context.Context, predictions.TradeJournalEntry) (predictions.TradeJournalEntry, error)
	ReviewTradeJournalEntry(context.Context, string, int64) (predictions.TradeJournalEntry, error)
	ListTradeJournalTags(context.Context, string) ([]predictions.TradeJournalTag, error)
	AddTradeJournalTag(context.Context, string, string) (predictions.TradeJournalTag, error)
	RetireTradeJournalTag(context.Context, string, int64) (predictions.TradeJournalTag, error)
}

func WithTradeJournal(store TradeJournalStore) Option {
	return func(s *server) { s.journal = store }
}

// TradeJournalAssessmentReader reads the assistant assessments of journal
// entries. The board only shows them; the MCP server writes them.
type TradeJournalAssessmentReader interface {
	ReadTradeJournalDetail(context.Context, string, int64) (predictions.TradeJournalDetail, error)
}

// WithTradeJournalAssessments shows the latest assessment on the journal
// detail page.
func WithTradeJournalAssessments(reader TradeJournalAssessmentReader) Option {
	return func(s *server) { s.assessments = reader }
}

var (
	journalSideLabels    = map[string]string{"long": "롱", "short": "숏"}
	journalEmotionLabels = map[string]string{
		"calm": "차분", "confident": "자신감", "impatient": "성급함", "anxious": "긴장",
	}
	journalStyleLabels       = map[string]string{"scalp": "단기", "swing": "중기", "position": "장기"}
	journalReviewStateLabels = map[string]string{"draft": "초안", "written": "작성함", "reviewed": "복기 완료"}
	journalResultLabels      = map[string]string{"win": "이익", "draw": "본전", "loss": "손실"}
	journalGradeLabels       = map[string]string{"met": "충족", "not_met": "미충족", "unknown": "알 수 없음"}
)

type journalChoice struct {
	Value, Label string
	Selected     bool
}

func journalLabelLookup(labels map[string]string) func(string) string {
	return func(value string) string {
		if label := labels[value]; label != "" {
			return label
		}
		return value
	}
}

func journalOptions(values []string, labelFor func(string) string, selected, emptyLabel string) []journalChoice {
	var out []journalChoice
	if emptyLabel != "" {
		out = append(out, journalChoice{Label: emptyLabel, Selected: selected == ""})
	}
	for _, value := range values {
		out = append(out, journalChoice{Value: value, Label: labelFor(value), Selected: selected == value})
	}
	return out
}

type journalTagChoice struct {
	Value, Label string
	Checked      bool
}

// journalTagChoices lists the fixed evidence vocabulary first, then this
// owner's active tags, then any selected tag no longer offered so an edit can
// keep or clear it.
func journalTagChoices(selected []string, tags []predictions.TradeJournalTag) []journalTagChoice {
	chosen := make(map[string]bool, len(selected))
	for _, tag := range selected {
		chosen[tag] = true
	}
	seen := make(map[string]bool, len(predictions.TopDownEvidenceKeys)+len(tags))
	var out []journalTagChoice
	for _, key := range predictions.TopDownEvidenceKeys {
		out = append(out, journalTagChoice{Value: key, Label: topDownEvidenceLabels[key], Checked: chosen[key]})
		seen[key] = true
	}
	for _, tag := range tags {
		if seen[tag.Label] {
			continue
		}
		out = append(out, journalTagChoice{Value: tag.Label, Label: tag.Label, Checked: chosen[tag.Label]})
		seen[tag.Label] = true
	}
	for _, tag := range selected {
		if seen[tag] {
			continue
		}
		out = append(out, journalTagChoice{Value: tag, Label: tag, Checked: true})
		seen[tag] = true
	}
	return out
}

func journalTagText(tags []string) string {
	if len(tags) == 0 {
		return "—"
	}
	labels := make([]string, 0, len(tags))
	for _, tag := range tags {
		if text := topDownEvidenceLabels[tag]; text != "" && slices.Contains(predictions.TopDownEvidenceKeys, tag) {
			labels = append(labels, text)
		} else {
			labels = append(labels, tag)
		}
	}
	return strings.Join(labels, " · ")
}

type journalFacts struct {
	R, ResultLabel, PnL, ReturnPct string
}

func newJournalFacts(entry predictions.TradeJournalEntry) journalFacts {
	d := predictions.DeriveTradeJournal(entry)
	facts := journalFacts{R: "—", ResultLabel: "—", PnL: "—", ReturnPct: "—"}
	if d.R != nil {
		facts.R = rrRounded(d.R) + "R"
	}
	if d.Result != "" {
		facts.ResultLabel = journalResultLabels[d.Result]
	}
	if d.PnL != nil {
		facts.PnL = rrText(d.PnL) + " " + entry.Currency
	}
	if d.ReturnPct != nil {
		facts.ReturnPct = rrText(d.ReturnPct) + "%"
	}
	return facts
}

type journalRowView struct {
	EntryID                                    int64
	Symbol, MarketLabel, SideLabel, StyleLabel string
	OpenedText                                 string
	journalFacts
	TagsText, ReviewStateLabel string
	NonEntry                   *predictions.TradeJournalNonEntry
}

func journalOptionalLabel(labels map[string]string, key, fallback string) string {
	if key == "" {
		return "—"
	}
	if label := labels[key]; label != "" {
		return label
	}
	return fallback
}

func newJournalRowView(entry predictions.TradeJournalEntry) journalRowView {
	return journalRowView{
		EntryID: entry.EntryID, Symbol: entry.Symbol, MarketLabel: label(entry.Market),
		SideLabel: journalSideLabels[entry.Side], StyleLabel: journalOptionalLabel(journalStyleLabels, entry.Style, entry.Style),
		OpenedText: practiceTime(entry.OpenedAt), journalFacts: newJournalFacts(entry),
		TagsText:         journalTagText(entry.SetupTags),
		ReviewStateLabel: journalReviewStateLabels[entry.ReviewState],
	}
}

type journalFilterView struct {
	Result, ReviewState, Style, Tag, Market      string
	Results, ReviewStates, Styles, Tags, Markets []journalChoice
}

func journalFilterOptions(f journalFilter, tags []predictions.TradeJournalTag) journalFilterView {
	view := journalFilterView{
		Result: f.result, ReviewState: f.reviewState, Style: f.style, Tag: f.tag, Market: f.market,
		Results:      journalOptions(predictions.TradeJournalResults, journalLabelLookup(journalResultLabels), f.result, "전체"),
		ReviewStates: journalOptions(predictions.TradeJournalReviewStates, journalLabelLookup(journalReviewStateLabels), f.reviewState, "전체"),
		Styles:       journalOptions(predictions.TradeJournalStyles, journalLabelLookup(journalStyleLabels), f.style, "전체"),
		Markets:      journalOptions(predictions.TradeJournalMarkets, label, f.market, "전체"),
	}
	seen := make(map[string]bool)
	view.Tags = append(view.Tags, journalChoice{Label: "전체", Selected: f.tag == ""})
	for _, key := range predictions.TopDownEvidenceKeys {
		if seen[key] {
			continue
		}
		view.Tags = append(view.Tags, journalChoice{Value: key, Label: topDownEvidenceLabels[key], Selected: f.tag == key})
		seen[key] = true
	}
	for _, tag := range tags {
		if seen[tag.Label] {
			continue
		}
		view.Tags = append(view.Tags, journalChoice{Value: tag.Label, Label: tag.Label, Selected: f.tag == tag.Label})
		seen[tag.Label] = true
	}
	if f.tag != "" && !seen[f.tag] {
		view.Tags = append(view.Tags, journalChoice{Value: f.tag, Label: f.tag, Selected: true})
	}
	return view
}

type journalListPage struct {
	Pause            []string
	Rows             []journalRowView
	Filters          journalFilterView
	OwnerTags        []predictions.TradeJournalTag
	PrevURL, NextURL string
	Error            string
	ShowPending      bool
	ShowNonEntry     bool
}

type journalFilter struct {
	result, reviewState, style, tag, market string
	page                                    int
}

func parseJournalFilter(q url.Values) (journalFilter, bool) {
	f := journalFilter{result: q.Get("result"), reviewState: q.Get("review_state"), style: q.Get("style"),
		tag: q.Get("tag"), market: q.Get("market"), page: 1}
	if f.result != "" && !slices.Contains(predictions.TradeJournalResults, f.result) {
		return f, false
	}
	if f.reviewState != "" && !slices.Contains(predictions.TradeJournalReviewStates, f.reviewState) {
		return f, false
	}
	if f.style != "" && !slices.Contains(predictions.TradeJournalStyles, f.style) {
		return f, false
	}
	if f.market != "" && !slices.Contains(predictions.TradeJournalMarkets, f.market) {
		return f, false
	}
	if f.tag != "" && utf8.RuneCountInString(f.tag) > predictions.TradeJournalTagMaxLength {
		return f, false
	}
	if raw := q.Get("page"); raw != "" {
		page, err := strconv.Atoi(raw)
		if err != nil || page < 1 {
			return f, false
		}
		f.page = page
	}
	return f, true
}

func journalListURL(f journalFilter, page int) string {
	q := url.Values{}
	for key, value := range map[string]string{
		"result": f.result, "review_state": f.reviewState, "style": f.style, "tag": f.tag, "market": f.market,
	} {
		if value != "" {
			q.Set(key, value)
		}
	}
	if page > 1 {
		q.Set("page", strconv.Itoa(page))
	}
	if len(q) == 0 {
		return "/journal"
	}
	return "/journal?" + q.Encode()
}

func (s server) journalOwner(w http.ResponseWriter, r *http.Request) (string, bool) {
	identity, ok := auth.IdentityFrom(r.Context())
	if !ok || strings.TrimSpace(identity.Email) == "" {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return "", false
	}
	if s.journal == nil {
		http.NotFound(w, r)
		return "", false
	}
	return auth.PrincipalKey(identity.Email), true
}

// journalListData applies the filters in Go because result is derived from R,
// never stored. The store returns current entries newest entry id first.
func (s server) journalListData(ctx context.Context, owner string, f journalFilter) (journalListPage, bool) {
	page := journalListPage{Filters: journalFilterOptions(f, nil)}
	_, page.ShowPending = s.journal.(journalPendingStore)
	loadFailed := false
	tags, err := s.journal.ListTradeJournalTags(ctx, owner)
	if err != nil {
		page.Error = "태그를 불러오지 못했습니다."
		loadFailed = true
	} else {
		page.OwnerTags = tags
		page.Filters = journalFilterOptions(f, tags)
	}
	entries, err := s.journal.ListTradeJournalEntries(ctx, owner)
	if err != nil {
		if page.Error == "" {
			page.Error = "거래 일지를 불러오지 못했습니다."
		}
		return page, true
	}
	page.Pause = journalPauseLabels(entries)
	filtered := make([]journalRowView, 0, len(entries))
	for _, entry := range entries {
		derived := predictions.DeriveTradeJournal(entry)
		if f.result != "" && derived.Result != f.result {
			continue
		}
		if f.reviewState != "" && entry.ReviewState != f.reviewState {
			continue
		}
		if f.style != "" && entry.Style != f.style {
			continue
		}
		if f.market != "" && entry.Market != f.market {
			continue
		}
		if f.tag != "" && !slices.Contains(entry.SetupTags, f.tag) {
			continue
		}
		filtered = append(filtered, newJournalRowView(entry))
	}
	if store, ok := s.journal.(journalNonEntryStore); ok {
		page.ShowNonEntry = true
		if f.result == "" && f.reviewState == "" && f.style == "" && f.market == "" {
			nonEntries, err := store.ListTradeJournalNonEntries(ctx, owner)
			if err != nil {
				page.Error = "미진입 기록을 불러오지 못했습니다."
				loadFailed = true
			}
			for _, record := range nonEntries {
				if f.tag == "" || slices.Contains(record.SetupTags, f.tag) {
					filtered = append(filtered, journalNonEntryRow(record))
				}
			}
			slices.SortFunc(filtered, func(a, b journalRowView) int { return cmp.Compare(b.EntryID, a.EntryID) })
		}
	}
	start := 0
	if f.page > 1 {
		if f.page-1 > len(filtered)/tradeJournalPageSize+1 {
			start = len(filtered)
		} else {
			start = (f.page - 1) * tradeJournalPageSize
		}
	}
	if start > len(filtered) {
		start = len(filtered)
	}
	end := start + tradeJournalPageSize
	if end > len(filtered) {
		end = len(filtered)
	}
	page.Rows = filtered[start:end]
	if f.page > 1 {
		page.PrevURL = journalListURL(f, f.page-1)
	}
	if end < len(filtered) {
		page.NextURL = journalListURL(f, f.page+1)
	}
	return page, loadFailed
}

func (s server) journalList(w http.ResponseWriter, r *http.Request) {
	owner, ok := s.journalOwner(w, r)
	if !ok {
		return
	}
	f, valid := parseJournalFilter(r.URL.Query())
	if !valid {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "same-origin")
	page, loadFailed := s.journalListData(r.Context(), owner, f)
	status := http.StatusOK
	if loadFailed {
		status = http.StatusServiceUnavailable
	}
	s.render(w, r, "journal-list", page, status)
}

func journalErrorStatus(err error) (string, int) {
	switch {
	case errors.Is(err, predictions.ErrTradeJournalNotFound):
		return "거래 일지를 찾을 수 없습니다.", http.StatusNotFound
	case errors.Is(err, predictions.ErrTradeJournalDuplicate):
		return "이미 일지가 있는 항목입니다.", http.StatusConflict
	case errors.Is(err, predictions.ErrTradeJournalPlanLocked):
		return "진입 계획이 잠겼습니다. 계획 기록 없이 실제 거래를 다시 저장할 수 있습니다.", http.StatusConflict
	case errors.Is(err, predictions.ErrTradeJournalConflict):
		return "다른 화면에서 이 일지가 먼저 바뀌었습니다. 새로고침 후 다시 수정하세요.", http.StatusConflict
	case errors.Is(err, predictions.ErrInvalid):
		return "입력값을 확인하세요. 가격·수량, 방향과 손절가, 목표·익절 비중, 태그와 글 길이를 확인합니다.", http.StatusUnprocessableEntity
	default:
		var rejected *predictions.Rejected
		if errors.As(err, &rejected) {
			return "입력값이 규칙에 맞지 않습니다.", http.StatusUnprocessableEntity
		}
		return "거래 일지를 저장하지 못했습니다.", http.StatusServiceUnavailable
	}
}

func journalTagErrorStatus(err error) (string, int) {
	switch {
	case errors.Is(err, predictions.ErrTradeJournalNotFound):
		return "태그를 찾을 수 없습니다.", http.StatusNotFound
	case errors.Is(err, predictions.ErrInvalid):
		return "태그는 1–20자로 입력하고, 고정 근거 이름과 겹치지 않게 하며, 한 사람당 30개 이하로 유지하세요.", http.StatusUnprocessableEntity
	default:
		var rejected *predictions.Rejected
		if errors.As(err, &rejected) {
			return "태그를 저장할 수 없습니다.", http.StatusUnprocessableEntity
		}
		return "태그를 저장하지 못했습니다.", http.StatusServiceUnavailable
	}
}

func (s server) journalTagAdd(w http.ResponseWriter, r *http.Request) {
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
	r.Body = http.MaxBytesReader(w, r.Body, maxPositionForm)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "잘못된 요청입니다.", http.StatusBadRequest)
		return
	}
	if _, err := s.journal.AddTradeJournalTag(r.Context(), owner, strings.TrimSpace(form(r, "label"))); err != nil {
		msg, status := journalTagErrorStatus(err)
		if status == http.StatusNotFound {
			http.NotFound(w, r)
			return
		}
		page, _ := s.journalListData(r.Context(), owner, journalFilter{page: 1})
		page.Error = msg
		s.render(w, r, "journal-list", page, status)
		return
	}
	http.Redirect(w, r, "/journal", http.StatusSeeOther)
}

func (s server) journalTagRetire(w http.ResponseWriter, r *http.Request) {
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
	r.Body = http.MaxBytesReader(w, r.Body, maxPositionForm)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "잘못된 요청입니다.", http.StatusBadRequest)
		return
	}
	id, err := strconv.ParseInt(form(r, "id"), 10, 64)
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return
	}
	if _, err := s.journal.RetireTradeJournalTag(r.Context(), owner, id); err != nil {
		msg, status := journalTagErrorStatus(err)
		if status == http.StatusNotFound {
			http.NotFound(w, r)
			return
		}
		page, _ := s.journalListData(r.Context(), owner, journalFilter{page: 1})
		page.Error = msg
		s.render(w, r, "journal-list", page, status)
		return
	}
	http.Redirect(w, r, "/journal", http.StatusSeeOther)
}

type journalTargetField struct {
	Index int
	Value string
}

type journalTPField struct {
	Index         int
	Price, Weight string
}

type journalFormInput struct {
	OpenedText, ClosedText string
	Targets                [predictions.TradeJournalTargetsMax]string
	TPLevels               [predictions.TradeJournalTPLevelsMax]predictions.TradeJournalTPLevel
}

func journalInputFromEntry(entry predictions.TradeJournalEntry) journalFormInput {
	var in journalFormInput
	if !entry.OpenedAt.IsZero() {
		in.OpenedText = entry.OpenedAt.In(kst).Format(practiceDateTime)
	}
	if entry.ClosedAt != nil {
		in.ClosedText = entry.ClosedAt.In(kst).Format(practiceDateTime)
	}
	for i := range len(in.Targets) {
		if i < len(entry.Targets) {
			in.Targets[i] = entry.Targets[i]
		}
	}
	for i := range len(in.TPLevels) {
		if i < len(entry.TPLevels) {
			in.TPLevels[i] = entry.TPLevels[i]
		}
	}
	return in
}

func journalEntryFromValues(values url.Values) (predictions.TradeJournalEntry, journalFormInput, error) {
	entry := predictions.TradeJournalEntry{
		Source: "manual", Market: strings.TrimSpace(values.Get("market")), Symbol: strings.TrimSpace(values.Get("symbol")),
		Side: strings.TrimSpace(values.Get("side")), Style: strings.TrimSpace(values.Get("style")),
		Emotion: strings.TrimSpace(values.Get("emotion")), EntryPrice: strings.TrimSpace(values.Get("entry_price")),
		ExitPrice: strings.TrimSpace(values.Get("exit_price")), InitialStop: strings.TrimSpace(values.Get("initial_stop")),
		Quantity: strings.TrimSpace(values.Get("quantity")), Fee: strings.TrimSpace(values.Get("fee")),
		Regime: values.Get("regime"), CostUnknown: values.Get("cost_unknown") == "1",
		PnL: strings.TrimSpace(values.Get("pnl")), Currency: strings.TrimSpace(values.Get("currency")),
		EntryReason: strings.TrimSpace(values.Get("entry_reason")), ExitReason: strings.TrimSpace(values.Get("exit_reason")),
		Lesson: strings.TrimSpace(values.Get("lesson")), ReviewState: strings.TrimSpace(values.Get("review_state")),
		Criterion:  parseCriterionChoice(values.Get("criterion")),
		PlanUpdate: journalPlanUpdateFromForm(values), MarkStarted: values.Get("mark_started") == "1",
	}
	for _, tag := range values["setup_tags"] {
		entry.SetupTags = append(entry.SetupTags, strings.TrimSpace(tag))
	}
	var in journalFormInput
	for i := range len(in.Targets) {
		value := strings.TrimSpace(values.Get("target_" + strconv.Itoa(i+1)))
		in.Targets[i] = value
		if value != "" {
			entry.Targets = append(entry.Targets, value)
		}
	}
	for i := range len(in.TPLevels) {
		price := strings.TrimSpace(values.Get("tp_price_" + strconv.Itoa(i+1)))
		weight := strings.TrimSpace(values.Get("tp_weight_" + strconv.Itoa(i+1)))
		in.TPLevels[i] = predictions.TradeJournalTPLevel{Price: price, Weight: weight}
		if price != "" || weight != "" {
			entry.TPLevels = append(entry.TPLevels, predictions.TradeJournalTPLevel{Price: price, Weight: weight})
		}
	}
	in.OpenedText = strings.TrimSpace(values.Get("opened_at"))
	in.ClosedText = strings.TrimSpace(values.Get("closed_at"))
	if in.OpenedText != "" {
		opened, err := time.ParseInLocation(practiceDateTime, in.OpenedText, kst)
		if err != nil {
			return entry, in, err
		}
		entry.OpenedAt = opened
	}
	if in.ClosedText != "" {
		closed, err := time.ParseInLocation(practiceDateTime, in.ClosedText, kst)
		if err != nil {
			return entry, in, err
		}
		entry.ClosedAt = &closed
	}
	return entry, in, nil
}

var journalRegimeLabels = map[string]string{"trend": "추세", "range": "횡보", "unknown": "미지정"}

func journalRegimeOptions(selected string) []journalChoice {
	return journalOptions(predictions.TradeJournalRegimes(), journalLabelLookup(journalRegimeLabels), selected, "")
}

type journalFormView struct {
	Regimes                          []journalChoice
	Action, SubmitLabel              string
	Entry                            predictions.TradeJournalEntry
	OpenedText, ClosedText           string
	Targets                          []journalTargetField
	TPLevels                         []journalTPField
	Markets, Sides, Styles, Emotions []journalChoice
	ReviewStates, Currencies         []journalChoice
	TagChoices                       []journalTagChoice
	Risk                             []topDownRiskPreviewRow
	// Pending is the key of the pending item the form was filled from.
	Pending string
	// Criteria is empty when there is no criterion to choose or keep.
	Criteria                     []journalChoice
	PlanEditable, StartAvailable bool
	PlanLevels                   []journalTPField
	PlanRiskPct, PlannedR        string
}

func buildJournalFormView(action, submit string, entry predictions.TradeJournalEntry, in journalFormInput, tags []predictions.TradeJournalTag) journalFormView {
	currencies := rrCurrencies
	if entry.Currency != "" && !slices.Contains(rrCurrencies, entry.Currency) {
		currencies = append(append([]string(nil), rrCurrencies...), entry.Currency)
	}
	form := journalFormView{
		Action: action, SubmitLabel: submit, Entry: entry, OpenedText: in.OpenedText, ClosedText: in.ClosedText,
		Markets:      journalOptions(predictions.TradeJournalMarkets, label, entry.Market, "선택"),
		Sides:        journalOptions(predictions.TradeJournalSides, journalLabelLookup(journalSideLabels), entry.Side, "선택"),
		Styles:       journalOptions(predictions.TradeJournalStyles, journalLabelLookup(journalStyleLabels), entry.Style, "선택"),
		Emotions:     journalOptions(predictions.TradeJournalEmotions, journalLabelLookup(journalEmotionLabels), entry.Emotion, "선택"),
		ReviewStates: journalOptions(predictions.TradeJournalReviewStates, journalLabelLookup(journalReviewStateLabels), entry.ReviewState, "선택"),
		Currencies:   journalOptions(currencies, func(value string) string { return value }, entry.Currency, "선택"),
		TagChoices:   journalTagChoices(entry.SetupTags, tags),
		Regimes:      journalRegimeOptions(predictions.TradeJournalRegimeOrUnknown(entry.Regime)),
		Risk:         journalRiskRows(entry.Market, entry.Side, entry.EntryPrice, entry.InitialStop, in.Targets[:]),
	}
	for i := range len(in.Targets) {
		form.Targets = append(form.Targets, journalTargetField{Index: i + 1, Value: in.Targets[i]})
	}
	for i := range len(in.TPLevels) {
		form.TPLevels = append(form.TPLevels, journalTPField{Index: i + 1, Price: in.TPLevels[i].Price, Weight: in.TPLevels[i].Weight})
	}
	form.PlanEditable = entry.Plan == nil || nowFunc().Before(entry.PlanCutoff())
	form.StartAvailable = entry.EntryID != 0 && nowFunc().Before(entry.PlanCutoff())
	var sizing predictions.TradeJournalPlanSizing
	if entry.PlanUpdate != nil {
		sizing = *entry.PlanUpdate
	} else if entry.Plan != nil {
		sizing = entry.Plan.TradeJournalPlanSizing
	}
	form.PlanRiskPct, form.PlannedR = sizing.RiskPct, sizing.PlannedR
	for i := range predictions.TradeJournalTPLevelsMax {
		level := journalTPField{Index: i + 1}
		if i < len(sizing.EntryLevels) {
			level.Price, level.Weight = sizing.EntryLevels[i].Price, sizing.EntryLevels[i].Weight
		}
		form.PlanLevels = append(form.PlanLevels, level)
	}
	return form
}

// criterionVersionLister is the part of the criteria store the journal form
// offers choices from.
type criterionVersionLister interface {
	ListCriterionVersions(context.Context, string) ([]predictions.CriterionVersion, error)
}

func criterionChoiceValue(ref predictions.CriterionRef) string {
	if ref.IsZero() {
		return ""
	}
	return ref.Key + "@" + strconv.Itoa(ref.Version)
}

// parseCriterionChoice reads a form value written by criterionChoiceValue. A
// malformed value becomes a reference that validation refuses.
func parseCriterionChoice(value string) predictions.CriterionRef {
	value = strings.TrimSpace(value)
	if value == "" {
		return predictions.CriterionRef{}
	}
	key, raw, _ := strings.Cut(value, "@")
	version, err := strconv.Atoi(raw)
	if err != nil || version < 1 {
		return predictions.CriterionRef{Key: value}
	}
	return predictions.CriterionRef{Key: key, Version: version}
}

// journalForm builds the entry form and its criterion choices: every saved
// version, so an entry can name the one it followed. The entry's own choice
// stays offered when the list cannot be read.
func (s server) journalForm(ctx context.Context, action, submit string, entry predictions.TradeJournalEntry, in journalFormInput, tags []predictions.TradeJournalTag) journalFormView {
	form := buildJournalFormView(action, submit, entry, in, tags)
	var versions []predictions.CriterionVersion
	if lister, ok := s.criteria.(criterionVersionLister); ok {
		versions, _ = lister.ListCriterionVersions(ctx, "")
	}
	selected := criterionChoiceValue(entry.Criterion)
	var values []string
	for _, v := range versions {
		values = append(values, criterionChoiceValue(predictions.CriterionRef{Key: v.Key, Version: v.Version}))
	}
	if selected != "" && !slices.Contains(values, selected) {
		values = append(values, selected)
	}
	if len(values) > 0 {
		form.Criteria = journalOptions(values, func(value string) string { return strings.Replace(value, "@", " v", 1) }, selected, "기록 안 함")
	}
	return form
}

type journalFormPage struct {
	Pause       []string
	PauseError  string
	Chart       *journalChartView
	Title       string
	Form        journalFormView
	Error, Note string
}

type journalDetailPage struct {
	Chart                                                      journalChartView
	Heading                                                    string
	Entry                                                      predictions.TradeJournalEntry
	Form                                                       journalFormView
	Error                                                      string
	EditOpen                                                   bool
	MarketLabel, SideLabel, StyleLabel, EmotionLabel           string
	ReviewStateLabel, OpenedText, ClosedAtText, ReviewedAtText string
	journalFacts
	TargetsText, TPText, TagsText string
	ShowReviewButton              bool
	Assessment                    *journalAssessmentView
	AssessmentError               string
	PlanRows                      []journalPlanComparison
	PlanRecordedText              string
	PlanLate, PlanLocked          bool
	OperatorRules                 []journalRuleView
	Flags                         []journalFlagView
}

type journalGradeView struct {
	Label, Value string
}

type journalAssessmentView struct {
	Author, CreatedText  string
	EntryVersion         int
	CurrentVersion       int
	Older                bool
	Grades               []journalGradeView
	Findings, NextAction string
}

func newJournalAssessmentView(a predictions.TradeJournalAssessment, currentVersion int) *journalAssessmentView {
	view := &journalAssessmentView{
		Author: a.Author, CreatedText: practiceTime(a.CreatedAt),
		EntryVersion: a.EntryVersion, CurrentVersion: currentVersion, Older: a.EntryVersion < currentVersion,
		Findings: a.Findings, NextAction: a.NextAction,
	}
	for _, g := range []struct{ label, value string }{
		{"진입 전 계획", a.PlanBeforeEntry}, {"손절 준수", a.StopRespected}, {"손익비 1.5 이상", a.RRAtLeast15},
		{"상위 추세 방향", a.WithHTFTrend}, {"근거 개수 충족", a.GroundsCountOK},
	} {
		view.Grades = append(view.Grades, journalGradeView{Label: g.label, Value: journalLabelLookup(journalGradeLabels)(g.value)})
	}
	return view
}

func (s server) readJournalDetail(ctx context.Context, owner string, id int64) (predictions.TradeJournalDetail, error) {
	if s.assessments != nil {
		return s.assessments.ReadTradeJournalDetail(ctx, owner, id)
	}
	entry, err := s.journal.GetTradeJournalEntry(ctx, owner, id)
	return predictions.TradeJournalDetail{Entry: entry}, err
}

func (p *journalDetailPage) addAssessment(detail predictions.TradeJournalDetail) {
	if detail.AssessmentError != nil {
		p.AssessmentError = "어시스턴트 평가를 불러오지 못했습니다."
	} else if detail.Assessment != nil {
		p.Assessment = newJournalAssessmentView(*detail.Assessment, detail.Entry.Version)
	}
}

func journalTPText(levels []predictions.TradeJournalTPLevel) string {
	if len(levels) == 0 {
		return "—"
	}
	parts := make([]string, 0, len(levels))
	for _, level := range levels {
		if weight, ok := new(big.Rat).SetString(level.Weight); ok {
			percent := new(big.Rat).Mul(weight, big.NewRat(100, 1))
			parts = append(parts, level.Price+" ("+rrText(percent)+"%)")
		} else {
			parts = append(parts, level.Price)
		}
	}
	return strings.Join(parts, " · ")
}

func journalTargetsText(targets []string) string {
	if len(targets) == 0 {
		return "—"
	}
	return strings.Join(targets, " · ")
}

func journalDetailFrom(entry predictions.TradeJournalEntry, form journalFormView) journalDetailPage {
	page := journalDetailPage{
		Heading: "거래 일지 상세", Entry: entry, Form: form, journalFacts: newJournalFacts(entry),
		Flags:       journalFlagViews(entry),
		MarketLabel: label(entry.Market), SideLabel: journalSideLabels[entry.Side],
		StyleLabel:       journalOptionalLabel(journalStyleLabels, entry.Style, entry.Style),
		EmotionLabel:     journalOptionalLabel(journalEmotionLabels, entry.Emotion, entry.Emotion),
		ReviewStateLabel: journalReviewStateLabels[entry.ReviewState],
		OpenedText:       practiceTime(entry.OpenedAt), ClosedAtText: "보유 중",
		TargetsText: journalTargetsText(entry.Targets), TPText: journalTPText(entry.TPLevels),
		TagsText: journalTagText(entry.SetupTags),
		// A review needs R, so an entry without a stop is written first.
		ShowReviewButton: entry.ReviewState != "reviewed" && entry.InitialStop != "",
	}
	if entry.Plan != nil {
		page.PlanRows = journalPlanComparisonRows(entry)
		page.PlanRecordedText = practiceTime(entry.Plan.RecordedAt)
		page.PlanLate, page.PlanLocked = entry.PlanRecordedLate(), !nowFunc().Before(entry.PlanCutoff())
	}
	if entry.ClosedAt != nil {
		page.ClosedAtText = practiceTime(*entry.ClosedAt)
	}
	if entry.ReviewedAt != nil {
		page.ReviewedAtText = practiceTime(*entry.ReviewedAt)
	}
	return page
}

func journalNewEntry(owner string) predictions.TradeJournalEntry {
	return predictions.TradeJournalEntry{OwnerEmail: owner, Source: "manual", ReviewState: "draft", Fee: "0"}
}

func (s server) journalNew(w http.ResponseWriter, r *http.Request) {
	owner, ok := s.journalOwner(w, r)
	if !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "same-origin")
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		if key := r.URL.Query().Get("pending"); key != "" {
			s.journalPrefill(w, r, owner, key)
			return
		}
		tags, err := s.journal.ListTradeJournalTags(r.Context(), owner)
		entry := journalNewEntry(owner)
		pause, pauseErr := s.loadJournalPause(r.Context(), owner)
		page := journalFormPage{Title: "거래 일지 작성", Pause: pause,
			Form: s.journalForm(r.Context(), "/journal/new", "저장", entry, journalInputFromEntry(entry), tags)}
		if pauseErr != nil {
			page.PauseError = journalPauseLoadError
		}
		status := http.StatusOK
		if err != nil {
			page.Error = "태그를 불러오지 못했습니다."
			status = http.StatusServiceUnavailable
		}
		s.render(w, r, "journal-form", page, status)
		return
	}
	if !sameOrigin(r) {
		http.NotFound(w, r)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxJournalForm)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "잘못된 요청입니다.", http.StatusBadRequest)
		return
	}
	entry, in, parseErr := journalEntryFromValues(r.PostForm)
	entry.OwnerEmail, entry.Source = owner, "manual"
	pending := r.PostForm.Get("pending")
	if pending != "" {
		ref, ok := parsePendingKey(pending)
		if !ok {
			http.Error(w, "잘못된 요청입니다.", http.StatusBadRequest)
			return
		}
		entry.Source, entry.SourceRef = ref.Source, ref.Ref
		// A form without the cost_status field saves no cost confirmation, so a live trade keeps its costs unknown.
		if entry.Source == "live" && !r.PostForm.Has("cost_status") {
			entry.CostUnknown = true
		}
	}
	tags, tagErr := s.journal.ListTradeJournalTags(r.Context(), owner)
	page := journalFormPage{Title: "거래 일지 작성",
		Form: s.journalForm(r.Context(), "/journal/new", "저장", entry, in, tags)}
	page.Form.Pending = pending
	renderError := func(message string, status int) {
		var pauseErr error
		page.Pause, pauseErr = s.loadJournalPause(r.Context(), owner)
		page.PauseError = ""
		if pauseErr != nil {
			page.PauseError = journalPauseLoadError
		}
		if pending != "" {
			chart := s.journalChart(r.Context(), owner, entry, r.PostForm.Get("tf"), nowFunc())
			page.Chart = &chart
		}
		page.Error = message
		s.render(w, r, "journal-form", page, status)
	}
	if parseErr != nil {
		renderError("진입·청산 시각은 KST로 YYYY-MM-DDTHH:MM 형식이어야 합니다.", http.StatusUnprocessableEntity)
		return
	}
	if tagErr != nil {
		renderError("태그를 불러오지 못했습니다.", http.StatusServiceUnavailable)
		return
	}
	if entry.Source != "manual" && entry.InitialStop == "" {
		renderError(journalStopRequired, http.StatusUnprocessableEntity)
		return
	}
	saved, err := s.journal.SaveTradeJournalEntry(r.Context(), entry)
	if err != nil {
		msg, status := journalErrorStatus(err)
		if status == http.StatusNotFound {
			http.NotFound(w, r)
			return
		}
		renderError(msg, status)
		return
	}
	http.Redirect(w, r, "/journal/"+strconv.FormatInt(saved.EntryID, 10), http.StatusSeeOther)
}

func journalEntryID(r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return id, err == nil && id > 0
}

func (s server) journalDetail(w http.ResponseWriter, r *http.Request) {
	owner, ok := s.journalOwner(w, r)
	if !ok {
		return
	}
	id, ok := journalEntryID(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "same-origin")
	ctx := r.Context()
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		detail, err := s.readJournalDetail(ctx, owner, id)
		if err != nil {
			if errors.Is(err, predictions.ErrTradeJournalNotFound) {
				http.NotFound(w, r)
				return
			}
			s.render(w, r, "error", "거래 일지를 불러오지 못했습니다.", http.StatusServiceUnavailable)
			return
		}
		current := detail.Entry
		tags, tagErr := s.journal.ListTradeJournalTags(ctx, owner)
		form := s.journalForm(ctx, "/journal/"+strconv.FormatInt(id, 10), "수정 저장", current, journalInputFromEntry(current), tags)
		page := journalDetailFrom(current, form)
		page.Chart = s.journalChart(ctx, owner, current, r.URL.Query().Get("tf"), nowFunc())
		page.addAssessment(detail)
		if _, ok := s.journal.(journalOperatorReviewStore); ok {
			page.OperatorRules = journalRuleViews(current.OperatorReview)
		}
		status := http.StatusOK
		if tagErr != nil {
			page.Error = "태그를 불러오지 못했습니다."
			status = http.StatusServiceUnavailable
		}
		s.render(w, r, "journal-detail", page, status)
		return
	}
	if !sameOrigin(r) {
		http.NotFound(w, r)
		return
	}
	detail, err := s.readJournalDetail(ctx, owner, id)
	if err != nil {
		if errors.Is(err, predictions.ErrTradeJournalNotFound) {
			http.NotFound(w, r)
			return
		}
		s.render(w, r, "error", "거래 일지를 불러오지 못했습니다.", http.StatusServiceUnavailable)
		return
	}
	current := detail.Entry
	r.Body = http.MaxBytesReader(w, r.Body, maxJournalForm)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "잘못된 요청입니다.", http.StatusBadRequest)
		return
	}
	entry, in, parseErr := journalEntryFromValues(r.PostForm)
	entry.EntryID, entry.OwnerEmail = id, owner
	entry.Source, entry.SourceRef = current.Source, current.SourceRef
	entry.Plan, entry.PlanLockedAt = current.Plan, current.PlanLockedAt
	if !r.PostForm.Has("cost_status") {
		entry.CostUnknown = current.CostUnknown
	}
	if !r.PostForm.Has("regime") {
		entry.Regime = current.Regime
	}
	// The form uses minutes. Preserve the original timestamps when unchanged.
	if in.OpenedText == current.OpenedAt.In(kst).Format(practiceDateTime) {
		entry.OpenedAt = current.OpenedAt
	}
	if current.ClosedAt != nil && in.ClosedText == current.ClosedAt.In(kst).Format(practiceDateTime) {
		entry.ClosedAt = current.ClosedAt
	}
	// A form without the criterion field keeps the recorded one.
	if !r.PostForm.Has("criterion") {
		entry.Criterion = current.Criterion
	}
	var versionErr error
	if raw := strings.TrimSpace(r.PostForm.Get("base_version")); raw != "" {
		version, err := strconv.Atoi(raw)
		if err != nil || version < 0 {
			versionErr = errors.New("invalid base_version")
		} else {
			entry.Version = version
		}
	}
	tags, tagErr := s.journal.ListTradeJournalTags(ctx, owner)
	form := s.journalForm(ctx, "/journal/"+strconv.FormatInt(id, 10), "수정 저장", entry, in, tags)
	if current.Plan != nil && !nowFunc().Before(current.PlanCutoff()) {
		form.PlanEditable = false
	}
	page := journalDetailFrom(current, form)
	page.addAssessment(detail)
	if _, ok := s.journal.(journalOperatorReviewStore); ok {
		page.OperatorRules = journalRuleViews(current.OperatorReview)
	}
	page.EditOpen = true
	renderError := func(message string, status int) {
		page.Chart = s.journalChart(ctx, owner, current, r.URL.Query().Get("tf"), nowFunc())
		page.Error = message
		s.render(w, r, "journal-detail", page, status)
	}
	if parseErr != nil {
		renderError("진입·청산 시각은 KST로 YYYY-MM-DDTHH:MM 형식이어야 합니다.", http.StatusUnprocessableEntity)
		return
	}
	if versionErr != nil {
		renderError("입력값을 확인하세요.", http.StatusUnprocessableEntity)
		return
	}
	if tagErr != nil {
		renderError("태그를 불러오지 못했습니다.", http.StatusServiceUnavailable)
		return
	}
	if entry.Source != "manual" && entry.InitialStop == "" {
		renderError(journalStopRequired, http.StatusUnprocessableEntity)
		return
	}
	if _, err := s.journal.SaveTradeJournalEntry(ctx, entry); err != nil {
		msg, status := journalErrorStatus(err)
		if status == http.StatusNotFound {
			http.NotFound(w, r)
			return
		}
		renderError(msg, status)
		return
	}
	http.Redirect(w, r, "/journal/"+strconv.FormatInt(id, 10), http.StatusSeeOther)
}

func (s server) journalReview(w http.ResponseWriter, r *http.Request) {
	owner, ok := s.journalOwner(w, r)
	if !ok {
		return
	}
	id, ok := journalEntryID(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	if !sameOrigin(r) {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "same-origin")
	r.Body = http.MaxBytesReader(w, r.Body, maxJournalForm)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "잘못된 요청입니다.", http.StatusBadRequest)
		return
	}
	var err error
	if store, ok := s.journal.(journalOperatorReviewStore); ok && r.PostForm.Has("operator_review") {
		version, versionErr := strconv.Atoi(r.PostForm.Get("base_version"))
		if versionErr != nil || version <= 0 {
			http.Error(w, "복기할 일지 버전을 확인하세요.", http.StatusUnprocessableEntity)
			return
		}
		_, err = store.SaveTradeJournalReview(r.Context(), owner, id, version, journalOperatorReviewFromForm(r.PostForm))
	} else {
		_, err = s.journal.ReviewTradeJournalEntry(r.Context(), owner, id)
	}
	if err != nil {
		msg, status := journalErrorStatus(err)
		if status == http.StatusNotFound {
			http.NotFound(w, r)
			return
		}
		s.render(w, r, "error", msg, status)
		return
	}
	http.Redirect(w, r, "/journal/"+strconv.FormatInt(id, 10), http.StatusSeeOther)
}

func journalRiskRows(market, side, entry, stop string, targets []string) []topDownRiskPreviewRow {
	if side != "long" && side != "short" {
		return nil
	}
	low := big.NewRat(3, 2)
	var rows []topDownRiskPreviewRow
	for i, price := range targets {
		if price == "" {
			continue
		}
		out, reason := riskreward.Calculate(riskreward.Input{
			Market: market, Side: side, Entry: entry, Stop: stop, Targets: []string{price},
		})
		if reason != "" {
			continue
		}
		result := out.Targets[0]
		rows = append(rows, topDownRiskPreviewRow{
			Number: i + 1, Price: price, R: rrRounded(result.Ratio),
			BE:  rrRounded(new(big.Rat).Mul(result.BreakEven, big.NewRat(100, 1))) + "%",
			Low: result.Ratio.Cmp(low) < 0,
		})
	}
	return rows
}

func (s server) journalRiskPreview(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.journalOwner(w, r); !ok {
		return
	}
	if !sameOrigin(r) {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "same-origin")
	r.Body = http.MaxBytesReader(w, r.Body, maxPositionForm)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "잘못된 요청입니다.", http.StatusBadRequest)
		return
	}
	slots := make([]string, 0, predictions.TradeJournalTargetsMax)
	for i := range predictions.TradeJournalTargetsMax {
		slots = append(slots, form(r, "target_"+strconv.Itoa(i+1)))
	}
	rows := journalRiskRows(form(r, "market"), form(r, "side"), form(r, "entry_price"), form(r, "initial_stop"), slots)
	s.render(w, r, "chart-top-down-risk", rows, http.StatusOK)
}
