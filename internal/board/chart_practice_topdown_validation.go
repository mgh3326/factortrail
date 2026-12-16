package board

import (
	"math/big"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mgh3326/factortrail/internal/providers/predictions"
	"github.com/mgh3326/factortrail/internal/riskreward"
)

type topDownRiskPreviewRow struct {
	Number       int
	Price, R, BE string
	Low          bool
}

func parseTopDownForm(r *http.Request, market, symbol, currentTF string, trigger chartBar, zoneBars []chartBar) (predictions.TopDownPracticeRow, bool) {
	value := func(name string) string { return strings.TrimSpace(r.PostFormValue(name)) }
	deadline, deadlineErr := strconv.Atoi(value("td_deadline"))
	row := predictions.TopDownPracticeRow{
		Market: market, Symbol: symbol,
		HTF: value("td_htf"), HTFTrend: value("td_htf_trend"), ZoneTF: value("td_zone_tf"), TriggerTF: value("td_trigger_tf"),
		TriggerAt: trigger.At, Direction: value("td_direction"), Entry: value("td_entry"), Stop: value("td_stop"),
		Target: value("td_target"), Target2: value("td_target2"), Deadline: deadline,
		EvidenceOther: value("td_evidence_other"), Note: value("td_note"),
	}
	valid := value("kind") == predictions.PracticeTopDown && trigger.Known && !trigger.Partial && row.TriggerTF == currentTF
	valid = valid && (row.HTFTrend == "up" || row.HTFTrend == "down" || row.HTFTrend == "range")
	valid = valid && (row.Direction == "bull" || row.Direction == "bear")
	valid = valid && deadlineErr == nil && row.Deadline >= 1 && row.Deadline <= predictions.PracticeMaxDeadline
	valid = valid && utf8.ValidString(row.Note) && utf8.RuneCountInString(row.Note) <= 500
	valid = valid && utf8.ValidString(row.EvidenceOther) && utf8.RuneCountInString(row.EvidenceOther) <= 200
	valid = valid && topDownTimeframesOrdered(market, row.HTF, row.ZoneTF, row.TriggerTF)
	valid = valid && parseTopDownZone(r, &row, zoneBars, trigger)
	valid = valid && topDownPricesValid(market, row)
	valid = valid && topDownEvidenceValid(r, &row)
	return row, valid
}

func topDownTimeframesOrdered(market, htf, zoneTF, triggerTF string) bool {
	high := chartMarketStep(market, htf)
	zone := chartMarketStep(market, zoneTF)
	trigger := chartMarketStep(market, triggerTF)
	return high > zone && zone > trigger && trigger > 0
}

func parseTopDownZone(r *http.Request, row *predictions.TopDownPracticeRow, bars []chartBar, trigger chartBar) bool {
	seconds := func(name string) (time.Time, bool) {
		n, err := strconv.ParseInt(strings.TrimSpace(r.PostFormValue(name)), 10, 64)
		return time.Unix(n, 0).UTC(), err == nil
	}
	startAt, startOK := seconds("td_zone_start_t")
	endAt, endOK := seconds("td_zone_end_t")
	startPrice, endPrice := strings.TrimSpace(r.PostFormValue("td_zone_start_p")), strings.TrimSpace(r.PostFormValue("td_zone_end_p"))
	if !startOK || !endOK {
		return false
	}
	start, startFound := topDownZoneBarAt(bars, startAt)
	end, endFound := topDownZoneBarAt(bars, endAt)
	if !startFound || !endFound || !start.At.Before(end.At) || end.End.After(trigger.End) {
		return false
	}
	a, aOK := topDownDecimal(startPrice)
	b, bOK := topDownDecimal(endPrice)
	if !aOK || !bOK || a.Cmp(b) == 0 {
		return false
	}
	row.ZoneStartAt, row.ZoneEndAt = start.At, end.At
	row.ZoneTop, row.ZoneBottom = startPrice, endPrice
	if a.Cmp(b) < 0 {
		row.ZoneTop, row.ZoneBottom = endPrice, startPrice
	}
	return true
}

func topDownZoneBarAt(bars []chartBar, at time.Time) (chartBar, bool) {
	i := practiceIndex(bars, at)
	if i < 0 || i >= len(bars) || !bars[i].At.Equal(at) || !bars[i].Known || bars[i].Partial {
		return chartBar{}, false
	}
	return bars[i], true
}

func topDownDecimal(raw string) (*big.Rat, bool) {
	if len(raw) > 64 || strings.Trim(raw, "0123456789.") != "" {
		return nil, false
	}
	price, ok := exactPrice(raw)
	return price, ok && price.Sign() > 0
}

func topDownPricesValid(market string, row predictions.TopDownPracticeRow) bool {
	for _, raw := range []string{row.Entry, row.Stop, row.Target} {
		if _, ok := topDownDecimal(raw); !ok {
			return false
		}
	}
	if row.Target2 != "" {
		if _, ok := topDownDecimal(row.Target2); !ok {
			return false
		}
	}
	side := "long"
	if row.Direction == "bear" {
		side = "short"
	}
	targets := []string{row.Target}
	if row.Target2 != "" {
		targets = append(targets, row.Target2)
	}
	if _, reason := riskreward.Calculate(riskreward.Input{Market: market, Side: side, Entry: row.Entry, Stop: row.Stop, Targets: targets}); reason != "" {
		return false
	}
	if row.Target2 == "" {
		return true
	}
	first, _ := exactPrice(row.Target)
	second, _ := exactPrice(row.Target2)
	if row.Direction == "bull" {
		return second.Cmp(first) > 0
	}
	return second.Cmp(first) < 0
}

func topDownEvidenceValid(r *http.Request, row *predictions.TopDownPracticeRow) bool {
	allowed := map[string]bool{}
	for _, key := range predictions.TopDownEvidenceKeys {
		allowed[key] = true
	}
	seen := map[string]bool{}
	for _, key := range r.PostForm["td_evidence"] {
		key = strings.TrimSpace(key)
		if !allowed[key] || seen[key] {
			return false
		}
		seen[key] = true
		row.Evidence = append(row.Evidence, key)
	}
	if len(row.Evidence) == 0 {
		return false
	}
	hasOther := seen["other"]
	return hasOther == (row.EvidenceOther != "")
}

func topDownRiskPreview(market, direction, entry, stop, target, target2 string) []topDownRiskPreviewRow {
	if direction != "bull" && direction != "bear" {
		return nil
	}
	side := "long"
	if direction == "bear" {
		side = "short"
	}
	low := big.NewRat(3, 2)
	var rows []topDownRiskPreviewRow
	for i, price := range []string{target, target2} {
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
