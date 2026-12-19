package board

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

type journalNonEntryStore interface {
	AppendTradeJournalNonEntry(context.Context, predictions.TradeJournalNonEntry) (predictions.TradeJournalNonEntry, error)
	ListTradeJournalNonEntries(context.Context, string) ([]predictions.TradeJournalNonEntry, error)
}

var journalNonEntryReasonLabels = map[string]string{
	"rule_kept_skip": "기준을 지킨 미진입",
	"missed":         "놓친 진입",
	"other":          "기타 미진입",
}

func journalNonEntryRow(e predictions.TradeJournalNonEntry) journalRowView {
	return journalRowView{EntryID: e.ID, NonEntry: &e, Symbol: e.Symbol, OpenedText: practiceTime(e.ConsideredAt),
		TagsText: journalTagText(e.SetupTags), journalFacts: journalFacts{ResultLabel: journalNonEntryReasonLabels[e.Reason]}}
}

type journalNonEntryPage struct {
	Record                   predictions.TradeJournalNonEntry
	TimeText, Error          string
	Frames, Reasons, Regimes []journalChoice
	Tags                     []journalTagChoice
}

func (s server) journalNonEntry(w http.ResponseWriter, r *http.Request) {
	owner, ok := s.journalOwner(w, r)
	if !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "same-origin")
	ctx := r.Context()
	page := journalNonEntryPage{Record: predictions.TradeJournalNonEntry{OwnerEmail: owner},
		TimeText: nowFunc().In(kst).Format(practiceDateTime)}
	status := http.StatusOK
	if r.Method == http.MethodPost {
		if !sameOrigin(r) {
			http.NotFound(w, r)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxJournalForm)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "잘못된 요청입니다.", http.StatusBadRequest)
			return
		}
		page.TimeText = strings.TrimSpace(r.PostForm.Get("considered_at"))
		var err error
		page.Record.ConsideredAt, err = time.ParseInLocation(practiceDateTime, page.TimeText, kst)
		page.Record.Symbol = strings.TrimSpace(r.PostForm.Get("symbol"))
		page.Record.TF = r.PostForm.Get("tf")
		page.Record.Reason = r.PostForm.Get("reason")
		page.Record.Regime = r.PostForm.Get("regime")
		page.Record.Note = strings.TrimSpace(r.PostForm.Get("note"))
		page.Record.SetupTags = r.PostForm["setup_tags"]
		if err != nil {
			page.Error, status = "검토 시각은 KST로 YYYY-MM-DDTHH:MM 형식이어야 합니다.", http.StatusUnprocessableEntity
		} else {
			_, err = s.journal.(journalNonEntryStore).AppendTradeJournalNonEntry(ctx, page.Record)
			if err == nil {
				http.Redirect(w, r, "/journal", http.StatusSeeOther)
				return
			}
			page.Error, status = journalErrorStatus(err)
			if status == http.StatusServiceUnavailable {
				page.Error = "미진입 기록을 저장하지 못했습니다."
			}
		}
	}
	tags, err := s.journal.ListTradeJournalTags(ctx, owner)
	if err != nil {
		page.Error, status = "태그를 불러오지 못했습니다.", http.StatusServiceUnavailable
	}
	page.Regimes = journalRegimeOptions(predictions.TradeJournalRegimeOrUnknown(page.Record.Regime))
	page.Tags = journalTagChoices(page.Record.SetupTags, tags)
	page.Frames = journalOptions(predictions.TradeJournalNonEntryTimeframes(), func(tf string) string { return tf }, page.Record.TF, "선택")
	page.Reasons = journalOptions(predictions.TradeJournalNonEntryReasons, journalLabelLookup(journalNonEntryReasonLabels), page.Record.Reason, "선택")
	s.render(w, r, "journal-non-entry", page, status)
}
