package board

import (
	"net/http"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// setupOutcomeRow returns the all-regime row of the single setup tag these
// entries share, which is where the 승/패/본전/승률 columns of one row are compared.
func setupOutcomeRow(t *testing.T, entries []predictions.TradeJournalEntry) journalSetupAnalysisRow {
	t.Helper()
	for _, row := range journalSetupAnalysis(entries, nil, "") {
		if row.RegimeLabel == "전체" {
			return row
		}
	}
	t.Fatalf("no all-regime row in %d entries", len(entries))
	return journalSetupAnalysisRow{}
}

// A closed trade is judged by the rule 승률 uses, so a profit-only trade with
// no R and no net R is a win in the columns as well as in the rate.
func TestJournalSetupProfitOnlyTradesAreWins(t *testing.T) {
	var entries []predictions.TradeJournalEntry
	for i := range 5 {
		e := handlerJournalEntry(int64(i+1), "SYNTH")
		e.ExitPrice, e.PnL, e.InitialStop = "", "10", ""
		entries = append(entries, e)
	}
	row := setupOutcomeRow(t, entries)
	if row.Wins != 5 || row.Losses != 0 || row.Breakeven != 0 || row.Undecided != 0 || row.WinRate != "100%" {
		t.Fatalf("profit-only trades: %+v", row)
	}
}

// A live trade with unknown costs and an exit price has no net R, but its
// price R still decides its column and its share of 승률.
func TestJournalSetupLiveTradeCountedByPriceR(t *testing.T) {
	var entries []predictions.TradeJournalEntry
	live := handlerJournalEntry(1, "SYNTH")
	live.ClosedAt, live.ExitPrice, live.CostUnknown = nil, "92", true
	entries = append(entries, live)
	for i := range 4 {
		entries = append(entries, handlerJournalEntry(int64(i+2), "SYNTH"))
	}
	row := setupOutcomeRow(t, entries)
	if row.Wins != 4 || row.Losses != 1 || row.Breakeven != 0 || row.Undecided != 0 || row.WinRate != "80%" {
		t.Fatalf("live trade by price R: %+v", row)
	}
}

// Price R 0.07 is a win and −0.03 is a draw; the net R of both would have
// given the opposite columns.
func TestJournalSetupDrawBandUsesPriceR(t *testing.T) {
	var entries []predictions.TradeJournalEntry
	win := handlerJournalEntry(1, "SYNTH")
	win.ExitPrice = "100.7"
	draw := handlerJournalEntry(2, "SYNTH")
	draw.ExitPrice = "99.7"
	entries = append(entries, win, draw)
	for i := range 3 {
		entries = append(entries, handlerJournalEntry(int64(i+3), "SYNTH"))
	}
	row := setupOutcomeRow(t, entries)
	if row.Wins != 4 || row.Losses != 0 || row.Breakeven != 1 || row.WinRate != "80%" {
		t.Fatalf("draw band by price R: %+v", row)
	}
}

// A closed trade without a result is in none of the three columns, is counted
// as undecided beside 승률, and the text is absent when there are none.
func TestJournalSetupUndecidedClosedTrade(t *testing.T) {
	var entries []predictions.TradeJournalEntry
	undecided := handlerJournalEntry(1, "SYNTH")
	closedAt := undecided.OpenedAt.Add(time.Hour)
	undecided.ExitPrice, undecided.ClosedAt, undecided.InitialStop = "", &closedAt, ""
	entries = append(entries, undecided)
	for i := range 4 {
		entries = append(entries, handlerJournalEntry(int64(i+2), "SYNTH"))
	}
	row := setupOutcomeRow(t, entries)
	if row.Wins != 4 || row.Losses != 0 || row.Breakeven != 0 || row.Undecided != 1 || row.WinRate != "100%" {
		t.Fatalf("undecided closed trade: %+v", row)
	}

	h := journalHandlerFor(t, newMemJournal(entries...))
	body := request(t, h, http.MethodGet, "/journal/analysis", false, http.StatusOK)
	requireText(t, body, "판정 불가 1건", "승, 패, 본전과 승률은 같은 기준으로 셉니다.")

	var clean []predictions.TradeJournalEntry
	for i := range 5 {
		clean = append(clean, handlerJournalEntry(int64(i+10), "SYNTH"))
	}
	body = request(t, journalHandlerFor(t, newMemJournal(clean...)), http.MethodGet, "/journal/analysis", false, http.StatusOK)
	requireText(t, body, "<td>100%</td>")
	// The note also says 판정 불가, so check for the rendered marker only.
	rejectText(t, body, "<small>판정 불가")
}
