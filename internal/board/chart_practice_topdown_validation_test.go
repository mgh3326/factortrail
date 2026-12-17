package board

import (
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func validTopDownValues() url.Values {
	return url.Values{
		"kind":            {"top_down"},
		"td_htf":          {"1d"},
		"td_htf_trend":    {"up"},
		"td_zone_tf":      {"4h"},
		"td_trigger_tf":   {"1h"},
		"td_zone_start_t": {"1767571200"}, // 2026-01-05 00:00 UTC
		"td_zone_start_p": {"102"},
		"td_zone_end_t":   {"1767600000"}, // 2026-01-05 08:00 UTC
		"td_zone_end_p":   {"100"},
		"td_direction":    {"bull"},
		"td_entry":        {"101"},
		"td_stop":         {"99"},
		"td_target":       {"105"},
		"td_target2":      {"107"},
		"td_deadline":     {"12"},
		"td_evidence":     {"htf_trend_agrees", "order_block"},
		"td_note":         {"계획 메모"},
	}
}

func topDownZoneBars() []chartBar {
	var bars []chartBar
	for i := 0; i < 4; i++ {
		at := time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC).Add(time.Duration(i) * 4 * time.Hour)
		bars = append(bars, chartBar{At: at, End: at.Add(4 * time.Hour), OpenS: "100", HighS: "103", LowS: "99", CloseS: "101", Known: true, Follows: true})
	}
	return bars
}

func topDownTriggerBar() chartBar {
	at := time.Date(2026, 1, 5, 12, 0, 0, 0, time.UTC)
	return chartBar{At: at, End: at.Add(time.Hour), OpenS: "101", HighS: "102", LowS: "100", CloseS: "101", Known: true, Follows: true}
}

func parseTopDownTestForm(values url.Values) (bool, error) {
	req := httptest.NewRequest("POST", "/symbol/chart/practice", strings.NewReader(values.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if err := req.ParseForm(); err != nil {
		return false, err
	}
	_, ok := parseTopDownForm(req, "binance", "BTCUSDT", "1h", topDownTriggerBar(), topDownZoneBars())
	return ok, nil
}

func TestTopDownFormValidation(t *testing.T) {
	if ok, err := parseTopDownTestForm(validTopDownValues()); err != nil || !ok {
		t.Fatalf("valid form rejected: %v, %v", ok, err)
	}
	cases := map[string]func(url.Values){
		"step1 trend missing":     func(v url.Values) { v.Set("td_htf_trend", "") },
		"step1 wrong trend":       func(v url.Values) { v.Set("td_htf_trend", "flat") },
		"step1 unordered frames":  func(v url.Values) { v.Set("td_zone_tf", "1d") },
		"step1 unsupported frame": func(v url.Values) { v.Set("td_htf", "1w") },
		"step2 zone reversed": func(v url.Values) {
			v.Set("td_zone_start_t", v.Get("td_zone_end_t"))
			v.Set("td_zone_end_t", "1767571200")
		},
		"step2 zone not a bar":      func(v url.Values) { v.Set("td_zone_start_t", "1767571201") },
		"step2 zone overlaps":       func(v url.Values) { v.Set("td_zone_end_t", practiceBarTime(topDownTriggerBar())) }, // 12:00 4h bar overlaps trigger
		"step2 equal zone prices":   func(v url.Values) { v.Set("td_zone_end_p", v.Get("td_zone_start_p")) },
		"step3 bad direction":       func(v url.Values) { v.Set("td_direction", "long") },
		"step3 stop wrong side":     func(v url.Values) { v.Set("td_stop", "102") },
		"step3 target wrong side":   func(v url.Values) { v.Set("td_target", "100") },
		"step3 target2 not farther": func(v url.Values) { v.Set("td_target2", "104") },
		"step3 deadline missing":    func(v url.Values) { v.Set("td_deadline", "0") },
		"step3 evidence empty":      func(v url.Values) { v.Del("td_evidence") },
		"step3 evidence duplicate":  func(v url.Values) { v["td_evidence"] = []string{"fvg", "fvg"} },
		"step3 other without text":  func(v url.Values) { v["td_evidence"] = []string{"other"} },
		"step3 note too long":       func(v url.Values) { v.Set("td_note", strings.Repeat("가", 501)) },
		"wrong trigger tf":          func(v url.Values) { v.Set("td_trigger_tf", "4h") },
	}
	for name, mutate := range cases {
		values := validTopDownValues()
		mutate(values)
		if ok, err := parseTopDownTestForm(values); err != nil || ok {
			t.Errorf("%s: accepted or errored, ok=%v err=%v", name, ok, err)
		}
	}
}

func TestTopDownRiskPreviewFlagsLowR(t *testing.T) {
	rows := topDownRiskPreview("binance", "bull", "101", "99", "103", "105")
	if len(rows) != 2 {
		t.Fatalf("rows = %+v", rows)
	}
	if rows[0].R != "1" || rows[0].BE != "50%" || !rows[0].Low {
		t.Fatalf("target1 row = %+v", rows[0])
	}
	if rows[1].R != "2" || rows[1].BE != "33.333333%" || rows[1].Low {
		t.Fatalf("target2 row = %+v", rows[1])
	}
	bear := topDownRiskPreview("binance", "bear", "101", "103", "98", "")
	if len(bear) != 1 || bear[0].R != "1.5" || bear[0].Low {
		t.Fatalf("bear row = %+v", bear)
	}
}
