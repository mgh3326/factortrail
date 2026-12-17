package board

import (
	"math/big"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/predictions"
	"github.com/mgh3326/factortrail/internal/riskreward"
	"github.com/mgh3326/factortrail/internal/topdown"
)

type topDownRiskPreviewRow struct {
	Number       int
	Price, R, BE string
	Low          bool
}

func parseTopDownForm(r *http.Request, market, symbol, currentTF string, trigger chartBar, zoneBars []chartBar) (predictions.TopDownPracticeRow, bool) {
	value := func(name string) string { return strings.TrimSpace(r.PostFormValue(name)) }
	deadline, deadlineErr := strconv.Atoi(value("td_deadline"))
	if deadlineErr != nil {
		deadline = 0 // no rule accepts it
	}
	row := predictions.TopDownPracticeRow{
		Market: market, Symbol: symbol,
		HTF: value("td_htf"), HTFTrend: value("td_htf_trend"), ZoneTF: value("td_zone_tf"), TriggerTF: value("td_trigger_tf"),
		TriggerAt: trigger.At, Direction: value("td_direction"), Entry: value("td_entry"), Stop: value("td_stop"),
		Target: value("td_target"), Target2: value("td_target2"), Deadline: deadline,
		EvidenceOther: value("td_evidence_other"), Note: value("td_note"),
	}
	valid := value("kind") == predictions.PracticeTopDown && row.TriggerTF == currentTF &&
		topdown.Check(&row, topDownCorners(r), r.PostForm["td_evidence"], trigger, zoneBars) == ""
	return row, valid
}

// topDownCorners reads the zone box of the form; a time that does not parse
// leaves it empty, which no zone rule accepts.
func topDownCorners(r *http.Request) topdown.Corners {
	start, startErr := strconv.ParseInt(form(r, "td_zone_start_t"), 10, 64)
	end, endErr := strconv.ParseInt(form(r, "td_zone_end_t"), 10, 64)
	if startErr != nil || endErr != nil {
		return topdown.Corners{}
	}
	return topdown.Corners{
		StartAt: time.Unix(start, 0).UTC(), EndAt: time.Unix(end, 0).UTC(),
		PriceA: form(r, "td_zone_start_p"), PriceB: form(r, "td_zone_end_p"),
	}
}

func parseTopDownZone(r *http.Request, row *predictions.TopDownPracticeRow, bars []chartBar, trigger chartBar) bool {
	return topdown.SetZone(row, topDownCorners(r), bars, trigger)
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
