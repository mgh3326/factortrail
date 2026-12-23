package board

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

type memJournal struct {
	entries        map[int64]predictions.TradeJournalEntry
	tags           []predictions.TradeJournalTag
	listEntriesErr error
	nextEntry      int64
	nextTag        int64
}

func newMemJournal(entries ...predictions.TradeJournalEntry) *memJournal {
	m := &memJournal{entries: map[int64]predictions.TradeJournalEntry{}}
	for _, entry := range entries {
		if entry.EntryID == 0 {
			m.nextEntry++
			entry.EntryID = m.nextEntry
		}
		if entry.EntryID >= m.nextEntry {
			m.nextEntry = entry.EntryID + 1
		}
		if entry.Version == 0 {
			entry.Version = 1
		}
		m.entries[entry.EntryID] = entry
	}
	return m
}

func (m *memJournal) addSeedTag(owner, label string, retired bool) predictions.TradeJournalTag {
	m.nextTag++
	tag := predictions.TradeJournalTag{ID: m.nextTag, OwnerEmail: owner, Label: label, SavedAt: time.Date(2026, 1, 5, 2, 0, 0, 0, time.UTC)}
	if retired {
		at := tag.SavedAt.Add(time.Hour)
		tag.RetiredAt = &at
	}
	m.tags = append(m.tags, tag)
	return tag
}

func journalOwnerMatch(a, b string) bool {
	return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b))
}

func (m *memJournal) ListTradeJournalEntries(_ context.Context, owner string) ([]predictions.TradeJournalEntry, error) {
	if m.listEntriesErr != nil {
		return nil, m.listEntriesErr
	}
	var out []predictions.TradeJournalEntry
	for _, entry := range m.entries {
		if !entry.Deleted && journalOwnerMatch(entry.OwnerEmail, owner) {
			out = append(out, entry)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].EntryID > out[j].EntryID })
	return out, nil
}

func (m *memJournal) GetTradeJournalEntry(_ context.Context, owner string, id int64) (predictions.TradeJournalEntry, error) {
	entry, ok := m.entries[id]
	if !ok || entry.Deleted || !journalOwnerMatch(entry.OwnerEmail, owner) {
		return predictions.TradeJournalEntry{}, predictions.ErrTradeJournalNotFound
	}
	return entry, nil
}

func (m *memJournal) ownerLabels(owner string) []string {
	var labels []string
	for _, tag := range m.tags {
		if journalOwnerMatch(tag.OwnerEmail, owner) {
			labels = append(labels, tag.Label)
		}
	}
	return labels
}

func (m *memJournal) SaveTradeJournalEntry(_ context.Context, entry predictions.TradeJournalEntry) (predictions.TradeJournalEntry, error) {
	if err := entry.Validate(m.ownerLabels(entry.OwnerEmail)); err != nil {
		return predictions.TradeJournalEntry{}, err
	}
	now := nowFunc().UTC()
	entry.SavedAt = now
	entry.Deleted = false
	if entry.ReviewState == "reviewed" {
		reviewed := now
		entry.ReviewedAt = &reviewed
	} else {
		entry.ReviewedAt = nil
	}
	if entry.EntryID == 0 {
		m.nextEntry++
		entry.EntryID = m.nextEntry
		entry.Version = 1
	} else {
		current, ok := m.entries[entry.EntryID]
		if !ok || current.Deleted || !journalOwnerMatch(current.OwnerEmail, entry.OwnerEmail) {
			return predictions.TradeJournalEntry{}, predictions.ErrTradeJournalNotFound
		}
		if entry.Version != current.Version {
			return predictions.TradeJournalEntry{}, predictions.ErrTradeJournalConflict
		}
		entry.Version = current.Version + 1
		entry.OwnerEmail = current.OwnerEmail
	}
	m.entries[entry.EntryID] = entry
	return entry, nil
}

func (m *memJournal) ReviewTradeJournalEntry(_ context.Context, owner string, id int64) (predictions.TradeJournalEntry, error) {
	current, err := m.GetTradeJournalEntry(context.Background(), owner, id)
	if err != nil {
		return predictions.TradeJournalEntry{}, err
	}
	if current.ReviewState == "reviewed" {
		return current, nil
	}
	current.Version++
	current.ReviewState = "reviewed"
	now := nowFunc().UTC()
	current.ReviewedAt = &now
	current.SavedAt = now
	m.entries[id] = current
	return current, nil
}

func (m *memJournal) ListTradeJournalTags(_ context.Context, owner string) ([]predictions.TradeJournalTag, error) {
	var out []predictions.TradeJournalTag
	for _, tag := range m.tags {
		if tag.RetiredAt == nil && journalOwnerMatch(tag.OwnerEmail, owner) {
			out = append(out, tag)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (m *memJournal) AddTradeJournalTag(_ context.Context, owner, label string) (predictions.TradeJournalTag, error) {
	if err := predictions.ValidateTradeJournalTagLabel(label); err != nil {
		return predictions.TradeJournalTag{}, err
	}
	var active []predictions.TradeJournalTag
	for _, tag := range m.tags {
		if tag.RetiredAt == nil && journalOwnerMatch(tag.OwnerEmail, owner) {
			if strings.EqualFold(tag.Label, label) {
				return predictions.TradeJournalTag{}, fmt.Errorf("%w: duplicate active tag", predictions.ErrInvalid)
			}
			active = append(active, tag)
		}
	}
	if len(active) >= predictions.TradeJournalTagLimit {
		return predictions.TradeJournalTag{}, fmt.Errorf("%w: too many active tags", predictions.ErrInvalid)
	}
	m.nextTag++
	tag := predictions.TradeJournalTag{ID: m.nextTag, OwnerEmail: owner, Label: label, SavedAt: nowFunc().UTC()}
	m.tags = append(m.tags, tag)
	return tag, nil
}

func (m *memJournal) RetireTradeJournalTag(_ context.Context, owner string, id int64) (predictions.TradeJournalTag, error) {
	for i := range m.tags {
		tag := &m.tags[i]
		if tag.ID == id && tag.RetiredAt == nil && journalOwnerMatch(tag.OwnerEmail, owner) {
			retired := nowFunc().UTC()
			tag.RetiredAt = &retired
			return *tag, nil
		}
	}
	return predictions.TradeJournalTag{}, predictions.ErrTradeJournalNotFound
}

func journalHandlerFor(t *testing.T, mem *memJournal) http.Handler {
	t.Helper()
	h, err := New(&fixture{}, WithTradeJournal(mem))
	if err != nil {
		t.Fatal(err)
	}
	return withOperator(h, "owner@example.com")
}

func journalPost(t *testing.T, h http.Handler, path string, form url.Values, origin string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

func handlerJournalEntry(id int64, symbol string) predictions.TradeJournalEntry {
	opened := time.Date(2026, 1, 5, 2, 0, 0, 0, time.UTC)
	return predictions.TradeJournalEntry{
		EntryID: id, Version: 1, OwnerEmail: "owner@example.com", Source: "manual",
		Market: "kr", Symbol: symbol, Side: "long", OpenedAt: opened,
		EntryPrice: "100", InitialStop: "90", ExitPrice: "120", Quantity: "10", Fee: "5", Currency: "KRW",
		SetupTags: []string{"order_block"}, ReviewState: "written", SavedAt: opened,
	}
}

func validJournalPostForm() url.Values {
	opened := time.Date(2026, 1, 5, 10, 0, 0, 0, kst)
	return url.Values{
		"market": {"kr"}, "symbol": {"SYNTH"}, "side": {"long"}, "style": {"swing"}, "emotion": {"calm"},
		"currency": {"KRW"}, "opened_at": {opened.Format(practiceDateTime)},
		"closed_at":   {opened.Add(2 * time.Hour).Format(practiceDateTime)},
		"entry_price": {"100"}, "exit_price": {"120"}, "initial_stop": {"90"},
		"target_1": {"105"}, "target_2": {"120"}, "target_3": {""},
		"tp_price_1": {"105"}, "tp_weight_1": {"0.5"}, "tp_price_2": {"120"}, "tp_weight_2": {"0.5"},
		"quantity": {"10"}, "fee": {"5"}, "pnl": {""}, "entry_reason": {"entry note"}, "exit_reason": {"exit note"},
		"lesson": {"lesson note"}, "review_state": {"written"}, "setup_tags": {"order_block", "my setup"},
	}
}

func TestJournalListFiltersPaginationAndTags(t *testing.T) {
	mem := newMemJournal()
	mem.addSeedTag("owner@example.com", "my setup", false)
	mem.addSeedTag("owner@example.com", "old tag", true)
	for id := int64(1); id <= 25; id++ {
		mem.entries[id] = handlerJournalEntry(id, fmt.Sprintf("S%02d", id))
	}
	short := mem.entries[25]
	short.Side, short.InitialStop, short.ExitPrice = "short", "110", "80"
	short.Quantity, short.Fee, short.Currency, short.Market = "4", "2", "USDT", "binance"
	short.Style, short.Emotion, short.ReviewState, short.SetupTags = "swing", "confident", "reviewed", []string{"order_block", "my setup"}
	mem.entries[25] = short
	loss := mem.entries[24]
	loss.ExitPrice, loss.Style, loss.ReviewState, loss.SetupTags = "85", "scalp", "draft", []string{"fvg"}
	mem.entries[24] = loss
	open := mem.entries[23]
	open.ExitPrice, open.PnL, open.Currency, open.Market = "", "-3", "USD", "us"
	open.Style, open.ReviewState, open.SetupTags = "position", "written", []string{"other"}
	mem.entries[23] = open
	draw := mem.entries[22]
	draw.ExitPrice, draw.Quantity, draw.Fee = "100", "2", "1"
	draw.Style, draw.ReviewState, draw.SetupTags = "scalp", "reviewed", []string{"channel"}
	mem.entries[22] = draw
	h := journalHandlerFor(t, mem)

	body := request(t, h, http.MethodGet, "/journal", false, http.StatusOK)
	requireText(t, body, "거래 일지", `<a href="/journal">거래 일지</a>`, `<a href="/journal/25">S25</a>`,
		`<a href="/journal/new">거래 일지 작성</a>`, "이익", "2R", "78 USDT", "19.5%", "복기 완료", `href="/journal?page=2"`, "내 설정 태그", "my setup",
		`action="/journal/tags"`, `action="/journal/tags/retire"`, `name="id" value="1"`)
	rejectText(t, body, "old tag")
	if strings.Index(body, "<a href=\"/journal/25\">S25</a>") > strings.Index(body, "<a href=\"/journal/6\">S06</a>") {
		t.Fatal("newest entry did not come first")
	}
	rejectText(t, body, "<a href=\"/journal/5\">S05</a>")

	page2 := request(t, h, http.MethodGet, "/journal?page=2", false, http.StatusOK)
	requireText(t, page2, `<a href="/journal/5">S05</a>`, `<a href="/journal/1">S01</a>`, `href="/journal"`)
	rejectText(t, page2, `<a href="/journal/25">S25</a>`, `page=3`)
	requireText(t, page2, "이전")

	filtered := request(t, h, http.MethodGet, "/journal?result=loss", false, http.StatusOK)
	requireText(t, filtered, `<a href="/journal/24">S24</a>`, "손실")
	rejectText(t, filtered, "S25", "S23", "S22")
	drawOnly := request(t, h, http.MethodGet, "/journal?result=draw", false, http.StatusOK)
	requireText(t, drawOnly, `<a href="/journal/22">S22</a>`, "본전")
	rejectText(t, drawOnly, "S24", "S25")
	winBinance := request(t, h, http.MethodGet, "/journal?result=win&market=binance", false, http.StatusOK)
	requireText(t, winBinance, `<a href="/journal/25">S25</a>`)
	rejectText(t, winBinance, "S24", "S01")
	reviewed := request(t, h, http.MethodGet, "/journal?review_state=reviewed", false, http.StatusOK)
	requireText(t, reviewed, "S25", "S22")
	rejectText(t, reviewed, "S24", "S23")
	scalp := request(t, h, http.MethodGet, "/journal?style=scalp", false, http.StatusOK)
	requireText(t, scalp, "S24", "S22")
	rejectText(t, scalp, "S25")
	tagFilter := request(t, h, http.MethodGet, "/journal?"+url.Values{"tag": {"fvg"}}.Encode(), false, http.StatusOK)
	requireText(t, tagFilter, "S24")
	rejectText(t, tagFilter, "S25", "S22")
	ownerTag := request(t, h, http.MethodGet, "/journal?"+url.Values{"tag": {"my setup"}}.Encode(), false, http.StatusOK)
	requireText(t, ownerTag, "S25")
	rejectText(t, ownerTag, "S24")
	winPage2 := request(t, h, http.MethodGet, "/journal?result=win&page=2", false, http.StatusOK)
	requireText(t, winPage2, `<a href="/journal/2">S02</a>`, `<a href="/journal/1">S01</a>`, `href="/journal?result=win"`)
	rejectText(t, winPage2, "S25")

	for _, bad := range []string{
		"/journal?result=drawish", "/journal?review_state=done", "/journal?style=day", "/journal?market=nasdaq",
		"/journal?page=0", "/journal?page=x", "/journal?" + url.Values{"tag": {strings.Repeat("가", predictions.TradeJournalTagMaxLength+1)}}.Encode(),
	} {
		request(t, h, http.MethodGet, bad, false, http.StatusNotFound)
	}

	added := journalPost(t, h, "/journal/tags", url.Values{"label": {"new tag"}}, "http://example.com")
	if added.Code != http.StatusSeeOther || added.Header().Get("Location") != "/journal" {
		t.Fatalf("add tag = %d %q", added.Code, added.Header().Get("Location"))
	}
	body = request(t, h, http.MethodGet, "/journal", false, http.StatusOK)
	requireText(t, body, "new tag", `<option value="new tag">new tag</option>`)
	invalid := journalPost(t, h, "/journal/tags", url.Values{"label": {"FVG"}}, "http://example.com")
	if invalid.Code != http.StatusUnprocessableEntity || !strings.Contains(invalid.Body.String(), "태그는 1–20자로") {
		t.Fatalf("invalid tag = %d %s", invalid.Code, invalid.Body.String())
	}
	duplicate := journalPost(t, h, "/journal/tags", url.Values{"label": {"New Tag"}}, "http://example.com")
	if duplicate.Code != http.StatusUnprocessableEntity {
		t.Fatalf("duplicate tag = %d", duplicate.Code)
	}
	cross := journalPost(t, h, "/journal/tags", url.Values{"label": {"cross tag"}}, "")
	if cross.Code != http.StatusNotFound {
		t.Fatalf("cross-origin tag add = %d, want 404", cross.Code)
	}
	retired := journalPost(t, h, "/journal/tags/retire", url.Values{"id": {"1"}}, "http://example.com")
	if retired.Code != http.StatusSeeOther || retired.Header().Get("Location") != "/journal" {
		t.Fatalf("retire tag = %d %q", retired.Code, retired.Header().Get("Location"))
	}
	body = request(t, h, http.MethodGet, "/journal", false, http.StatusOK)
	rejectText(t, body, `<option value="my setup">`, `name="id" value="1"`)
	for _, bad := range []string{"999", "x"} {
		rec := journalPost(t, h, "/journal/tags/retire", url.Values{"id": {bad}}, "http://example.com")
		if rec.Code != http.StatusNotFound {
			t.Errorf("retire id %q = %d, want 404", bad, rec.Code)
		}
	}
	raw, err := New(&fixture{}, WithTradeJournal(mem))
	if err != nil {
		t.Fatal(err)
	}
	if rec := httptest.NewRecorder(); func() int {
		raw.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/journal", nil))
		return rec.Code
	}() != http.StatusUnauthorized {
		t.Fatal("unauthenticated /journal did not return 401")
	}
}

func TestJournalNewFormAndSave(t *testing.T) {
	mem := newMemJournal()
	mem.addSeedTag("owner@example.com", "my setup", false)
	h := journalHandlerFor(t, mem)
	body := request(t, h, http.MethodGet, "/journal/new", false, http.StatusOK)
	requireText(t, body, "<h1>거래 일지 작성</h1>", `action="/journal/new"`, `name="market"`, `name="symbol"`,
		`name="entry_price"`, `name="initial_stop"`, `name="target_1"`, `name="tp_price_1"`, `name="setup_tags"`,
		"오더블록", "my setup", `data-journal-form`, `data-journal-risk-url="/journal/risk-preview"`,
		`src="/assets/journal.js?v=`, `action="/journal/new"`, `name="review_state"`)

	valid := validJournalPostForm()
	rec := journalPost(t, h, "/journal/new", valid, "http://example.com")
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/journal/1" {
		t.Fatalf("new save = %d %q: %s", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}
	saved, ok := mem.entries[1]
	if !ok || saved.Version != 1 || saved.OwnerEmail != "owner@example.com" || saved.Source != "manual" ||
		saved.Symbol != "SYNTH" || strings.Join(saved.Targets, ",") != "105,120" || len(saved.TPLevels) != 2 ||
		strings.Join(saved.SetupTags, ",") != "order_block,my setup" || saved.Lesson != "lesson note" || saved.ClosedAt == nil {
		t.Fatalf("saved entry = %+v", saved)
	}
	detail := request(t, h, http.MethodGet, "/journal/1", false, http.StatusOK)
	requireText(t, detail, "SYNTH", "2R", "이익", "195 KRW", "19.5%", "오더블록 · my setup",
		`action="/journal/1"`, `action="/journal/1/review"`, "복기 완료", "수정 폼 열기",
		`1차 목표 · 0.5R`, `1.5R 미만`, `value="105"`, `value="order_block" checked`)

	before := len(mem.entries)
	for _, tc := range []struct {
		name   string
		mutate func(url.Values)
		want   string
	}{
		{"stop on wrong side", func(f url.Values) { f.Set("initial_stop", "110") }, "입력값을 확인하세요"},
		{"tp weights not one", func(f url.Values) { f.Set("tp_weight_2", "0.4") }, "입력값을 확인하세요"},
		{"unknown tag", func(f url.Values) { f.Set("setup_tags", "unknown tag") }, "입력값을 확인하세요"},
		{"bad emotion", func(f url.Values) { f.Set("emotion", "happy") }, "입력값을 확인하세요"},
		{"bad opened time", func(f url.Values) { f.Set("opened_at", "not-a-time") }, "YYYY-MM-DDTHH:MM"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			form := url.Values{}
			for key, values := range valid {
				form[key] = append([]string(nil), values...)
			}
			tc.mutate(form)
			rec := journalPost(t, h, "/journal/new", form, "http://example.com")
			if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), tc.want) {
				t.Fatalf("status %d body %.600s", rec.Code, rec.Body.String())
			}
			if strings.Contains(rec.Body.String(), `<h1>거래 일지 작성</h1>`) == false {
				t.Fatal("error page did not render the form")
			}
		})
	}
	if len(mem.entries) != before {
		t.Fatalf("invalid forms saved %d extra entries", len(mem.entries)-before)
	}
	noOrigin := journalPost(t, h, "/journal/new", valid, "")
	if noOrigin.Code != http.StatusNotFound {
		t.Fatalf("missing Origin = %d, want 404", noOrigin.Code)
	}
	raw, err := New(&fixture{}, WithTradeJournal(mem))
	if err != nil {
		t.Fatal(err)
	}
	rec = httptest.NewRecorder()
	raw.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/journal/new", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated /journal/new = %d, want 401", rec.Code)
	}
}

func TestJournalDetailEditReviewAndPreview(t *testing.T) {
	mem := newMemJournal(handlerJournalEntry(7, "SYNTH"))
	mem.addSeedTag("owner@example.com", "my setup", false)
	mem.entries[7] = func() predictions.TradeJournalEntry {
		e := handlerJournalEntry(7, "SYNTH")
		e.Lesson = "first lesson"
		return e
	}()
	h := journalHandlerFor(t, mem)

	detail := request(t, h, http.MethodGet, "/journal/7", false, http.StatusOK)
	requireText(t, detail, "거래 일지 상세", "SYNTH", "롱", "국내", "2R", "이익", "195 KRW", "19.5%",
		"first lesson", `action="/journal/7"`, `action="/journal/7/review"`, "복기 완료", `name="base_version" value="1"`)
	request(t, h, http.MethodGet, "/journal/999", false, http.StatusNotFound)
	request(t, h, http.MethodGet, "/journal/abc", false, http.StatusNotFound)

	edit := validJournalPostForm()
	edit.Set("base_version", "1")
	edit.Set("exit_price", "85")
	edit.Set("lesson", "edited lesson")
	rec := journalPost(t, h, "/journal/7", edit, "http://example.com")
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/journal/7" {
		t.Fatalf("edit = %d %q: %s", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}
	if current := mem.entries[7]; current.Version != 2 || current.ExitPrice != "85" || current.Lesson != "edited lesson" {
		t.Fatalf("edited entry = %+v", current)
	}
	detail = request(t, h, http.MethodGet, "/journal/7", false, http.StatusOK)
	requireText(t, detail, "edited lesson", "-1.5R", "손실", "-155 KRW", "-15.5%")
	rejectText(t, detail, "first lesson")

	stale := validJournalPostForm()
	stale.Set("base_version", "1")
	stale.Set("exit_price", "85")
	stale.Set("lesson", "stale draft lesson")
	rec = journalPost(t, h, "/journal/7", stale, "http://example.com")
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "다른 화면에서 이 일지가 먼저 바뀌었습니다") ||
		!strings.Contains(rec.Body.String(), "stale draft lesson") || !strings.Contains(rec.Body.String(), `<details open>`) {
		t.Fatalf("stale edit = %d %.800s", rec.Code, rec.Body.String())
	}
	if current := mem.entries[7]; current.Version != 2 || current.Lesson != "edited lesson" {
		t.Fatalf("stale edit changed entry = %+v", current)
	}

	bad := validJournalPostForm()
	bad.Set("base_version", "2")
	bad.Set("initial_stop", "110")
	rec = journalPost(t, h, "/journal/7", bad, "http://example.com")
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "입력값을 확인하세요") ||
		!strings.Contains(rec.Body.String(), "<details open>") {
		t.Fatalf("bad edit = %d %.600s", rec.Code, rec.Body.String())
	}
	if current := mem.entries[7]; current.Version != 2 {
		t.Fatalf("invalid edit changed version to %d", current.Version)
	}

	rec = journalPost(t, h, "/journal/7/review", url.Values{}, "http://example.com")
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/journal/7" {
		t.Fatalf("review = %d %q: %s", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}
	reviewed := mem.entries[7]
	if reviewed.Version != 3 || reviewed.ReviewState != "reviewed" || reviewed.ReviewedAt == nil {
		t.Fatalf("reviewed entry = %+v", reviewed)
	}
	detail = request(t, h, http.MethodGet, "/journal/7", false, http.StatusOK)
	requireText(t, detail, "복기 완료 · ")
	rejectText(t, detail, `action="/journal/7/review"`)
	again := journalPost(t, h, "/journal/7/review", url.Values{}, "http://example.com")
	if again.Code != http.StatusSeeOther || mem.entries[7].Version != 3 {
		t.Fatalf("second review = %d version %d", again.Code, mem.entries[7].Version)
	}
	for _, badReview := range []struct {
		path   string
		origin string
	}{
		{"/journal/999/review", "http://example.com"},
		{"/journal/7/review", ""},
	} {
		rec := journalPost(t, h, badReview.path, url.Values{}, badReview.origin)
		if rec.Code != http.StatusNotFound {
			t.Errorf("review %s origin=%q = %d, want 404", badReview.path, badReview.origin, rec.Code)
		}
	}

	preview := journalPost(t, h, "/journal/risk-preview", url.Values{
		"market": {"kr"}, "side": {"long"}, "entry_price": {"100"}, "initial_stop": {"90"},
		"target_1": {"103"}, "target_2": {"115"}, "target_3": {""},
	}, "http://example.com")
	if preview.Code != http.StatusOK {
		t.Fatalf("preview = %d %s", preview.Code, preview.Body.String())
	}
	body := preview.Body.String()
	requireText(t, body, `class="chart-note chart-line-err">1차 목표 · 0.3R`, `2차 목표 · 1.5R`, "손익분기 승률")
	if strings.Count(body, "1.5R 미만") != 1 {
		t.Fatalf("preview warning count = %d, body: %s", strings.Count(body, "1.5R 미만"), body)
	}
	shortPreview := journalPost(t, h, "/journal/risk-preview", url.Values{
		"market": {"binance"}, "side": {"short"}, "entry_price": {"100"}, "initial_stop": {"110"}, "target_1": {"90"},
	}, "http://example.com")
	requireText(t, shortPreview.Body.String(), "1차 목표 · 1R", "1.5R 미만")
	slotPreview := journalPost(t, h, "/journal/risk-preview", url.Values{
		"market": {"kr"}, "side": {"long"}, "entry_price": {"100"}, "initial_stop": {"90"},
		"target_1": {""}, "target_2": {"103"}, "target_3": {""},
	}, "http://example.com")
	if slotPreview.Code != http.StatusOK {
		t.Fatalf("slot preview = %d %s", slotPreview.Code, slotPreview.Body.String())
	}
	requireText(t, slotPreview.Body.String(), "2차 목표 · 0.3R", "1.5R 미만")
	rejectText(t, slotPreview.Body.String(), "1차 목표")
	emptyPreview := journalPost(t, h, "/journal/risk-preview", url.Values{"market": {"kr"}}, "http://example.com")
	if emptyPreview.Code != http.StatusOK || strings.TrimSpace(emptyPreview.Body.String()) != "" {
		t.Fatalf("incomplete preview = %d %q", emptyPreview.Code, emptyPreview.Body.String())
	}
	crossPreview := journalPost(t, h, "/journal/risk-preview", url.Values{"market": {"kr"}}, "")
	if crossPreview.Code != http.StatusNotFound {
		t.Fatalf("cross-origin preview = %d, want 404", crossPreview.Code)
	}
}

func TestJournalCurrencyOptionIsRetainedForEdit(t *testing.T) {
	for _, tc := range []struct {
		name     string
		currency string
		want     string
	}{
		{name: "unlisted currency", currency: "TUSD", want: `<option value="TUSD" selected>TUSD</option>`},
		{name: "listed currency", currency: "USDT", want: `<option value="USDT" selected>USDT</option>`},
		{name: "empty currency", currency: "", want: `<option value="" selected>선택</option>`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entry := handlerJournalEntry(7, "SYNTH")
			entry.Currency = tc.currency
			mem := newMemJournal(entry)
			mem.addSeedTag("owner@example.com", "my setup", false)
			h := journalHandlerFor(t, mem)
			body := request(t, h, http.MethodGet, "/journal/7", false, http.StatusOK)
			requireText(t, body, tc.want)
			selectStart := strings.Index(body, `<select name="currency"`)
			if selectStart < 0 {
				t.Fatal("currency select not rendered")
			}
			selectEnd := strings.Index(body[selectStart:], `</select>`)
			if selectEnd < 0 {
				t.Fatal("currency select did not close")
			}
			optionCount := strings.Count(body[selectStart:selectStart+selectEnd], "<option")
			wantOptionCount := len(rrCurrencies) + 1
			if tc.currency == "TUSD" {
				wantOptionCount++
			}
			if optionCount != wantOptionCount {
				t.Fatalf("currency options = %d, want %d", optionCount, wantOptionCount)
			}
			if tc.currency == "TUSD" {
				rejectText(t, body, `<option value="TUSD">TUSD</option>`)
				edit := validJournalPostForm()
				edit.Set("base_version", "1")
				edit.Set("currency", "TUSD")
				rec := journalPost(t, h, "/journal/7", edit, "http://example.com")
				if rec.Code != http.StatusSeeOther || mem.entries[7].Currency != "TUSD" {
					t.Fatalf("edit currency = status %d, entry %+v: %.600s", rec.Code, mem.entries[7], rec.Body.String())
				}
			}
		})
	}
}

const journalBrowserProbe = `
const report = (message) => { document.documentElement.dataset.journalProbe = message; };
window.addEventListener('error', ({message}) => report(message));
window.addEventListener('load', async () => {
  const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));
  const form = document.querySelector('[data-journal-form]');
  const risk = form?.querySelector('.journal-risk');
  if (!form || !risk) { report('missing form or preview'); return; }
  const set = (name, value) => {
    const el = form.elements.namedItem(name);
    if (!el) throw new Error('missing ' + name);
    el.value = value;
    el.dispatchEvent(new Event('input', {bubbles: true}));
  };
  try {
    set('market', 'kr'); set('side', 'long'); set('entry_price', '100'); set('initial_stop', '90');
    set('target_1', '103'); set('target_2', '115');
    for (let retry = 0; retry < 40; retry++) {
      await sleep(80);
      const errors = risk.querySelectorAll('.chart-line-err');
      if (errors.length === 1 && errors[0].textContent.includes('0.3R') && errors[0].textContent.includes('1.5R 미만') &&
          risk.textContent.includes('2차 목표 · 1.5R')) {
        report('verified');
        return;
      }
    }
    report('preview did not update: ' + risk.textContent);
  } catch (error) {
    report(error.message);
  }
});
`

func TestJournalLiveRiskPreviewInBrowser(t *testing.T) {
	chrome := testBrowser(t)
	mem := newMemJournal()
	h := journalHandlerFor(t, mem)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/journal-probe.js" {
			w.Header().Set("Content-Type", "text/javascript")
			_, _ = w.Write([]byte(journalBrowserProbe))
			return
		}
		if r.URL.Path == "/journal/new" && r.Method == http.MethodGet {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, r)
			for key, values := range rec.Header() {
				w.Header()[key] = values
			}
			w.WriteHeader(rec.Code)
			_, _ = w.Write([]byte(strings.Replace(rec.Body.String(), "<head>", `<head><script src="/journal-probe.js"></script>`, 1)))
			return
		}
		h.ServeHTTP(w, r)
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, chrome, "--headless", "--no-first-run", "--disable-gpu",
		"--user-data-dir="+filepath.Join(t.TempDir(), "chrome"), "--window-size=390,844",
		"--virtual-time-budget=6000", "--dump-dom", server.URL+"/journal/new")
	dom, err := cmd.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			t.Logf("browser stderr: %s", exit.Stderr)
		}
		t.Fatalf("headless browser: %v", err)
	}
	match := regexp.MustCompile(`data-journal-probe="([^"]+)"`).FindSubmatch(dom)
	if len(match) != 2 || string(match[1]) != "verified" {
		t.Fatalf("browser probe: %q; DOM %.1200s", match, dom)
	}
	t.Log(string(match[1]) + " at phone width")
}

func TestJournalSetupAnalysisAtPhoneWidth(t *testing.T) {
	chrome := testBrowser(t)
	var entries []predictions.TradeJournalEntry
	for i := range 5 {
		entries = append(entries, handlerJournalEntry(int64(i+1), "SYNTH"))
	}
	h := journalHandlerFor(t, newMemJournal(entries...))
	const probe = `
window.addEventListener('load', () => {
  const region = document.querySelector('.journal-setup-scroll');
  const root = document.documentElement;
  const headings = Array.from(region.querySelectorAll('th[scope="col"]'));
  region.scrollLeft = region.scrollWidth;
  const visibleRightEdge = headings.at(-1).getBoundingClientRect().right <= region.getBoundingClientRect().right + 1;
  const ok = window.innerWidth <= 500 && root.scrollWidth === root.clientWidth &&
    region.scrollWidth > region.clientWidth && region.scrollLeft > 0 && visibleRightEdge &&
    document.querySelector('select[name="regime"]').getBoundingClientRect().right <= root.clientWidth;
  root.dataset.journalPhone = ok ? 'verified' :
    [window.innerWidth, root.scrollWidth, root.clientWidth, region.scrollWidth, region.clientWidth, region.scrollLeft, visibleRightEdge].join(',');
});`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/setup-probe.js":
			w.Header().Set("Content-Type", "text/javascript")
			_, _ = w.Write([]byte(probe))
		case "/journal/analysis":
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, r)
			for key, values := range rec.Header() {
				w.Header()[key] = values
			}
			w.WriteHeader(rec.Code)
			_, _ = w.Write([]byte(strings.Replace(rec.Body.String(), "<head>", `<head><script src="/setup-probe.js"></script>`, 1)))
		default:
			h.ServeHTTP(w, r)
		}
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, chrome, "--headless", "--no-first-run", "--disable-gpu",
		"--user-data-dir="+filepath.Join(t.TempDir(), "chrome"), "--window-size=390,844",
		"--virtual-time-budget=6000", "--dump-dom", server.URL+"/journal/analysis")
	dom, err := cmd.Output()
	if err != nil {
		t.Fatalf("headless browser: %v", err)
	}
	match := regexp.MustCompile(`data-journal-phone="([^"]+)"`).FindSubmatch(dom)
	if len(match) != 2 || string(match[1]) != "verified" {
		t.Fatalf("phone-width probe: %q; DOM %.900s", match, dom)
	}
	t.Log("analysis filter and scrollable setup columns verified at phone width")
}
