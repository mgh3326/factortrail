package board

import (
	"strings"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

// nowFunc is overridden in tests for a fixed clock.
var nowFunc = time.Now

// etLoc is the US market timezone. LoadLocation may fail in minimal
// containers; fall back to a fixed EST offset so the board still renders.
var etLoc = func() *time.Location {
	if loc, err := time.LoadLocation("America/New_York"); err == nil {
		return loc
	}
	return time.FixedZone("EST", -5*60*60)
}()

// currentSession reports the live market session for the header. It never
// guesses from the stored run: KR/US come from published windows, crypto is
// always continuous, and anything without a known trading status is 미확인.
// Weekday holidays have no calendar feed, so weekdays are treated as trading
// days; weekends and gaps return 미확인.
func currentSession(market string) string {
	return currentSessionAt(market, nowFunc())
}

func currentSessionAt(market string, now time.Time) string {
	switch market {
	case "upbit", "binance":
		return "상시 거래"
	case "kr":
		t := now.In(kst)
		if t.Weekday() == time.Saturday || t.Weekday() == time.Sunday {
			return "미확인"
		}
		mins := t.Hour()*60 + t.Minute()
		switch {
		case mins >= 8*60 && mins <= 8*60+50:
			return "NXT 프리"
		case mins >= 9*60 && mins <= 15*60+30:
			return "KRX 정규장"
		case mins >= 15*60+40 && mins <= 20*60:
			// 16:00-20:00 overlaps KRX after and NXT after; prefer NXT
			// per the 16:46 repro (NXT 애프터).
			return "NXT 애프터"
		default:
			return "미확인"
		}
	case "us":
		t := now.In(etLoc)
		if t.Weekday() == time.Saturday || t.Weekday() == time.Sunday {
			return "미확인"
		}
		mins := t.Hour()*60 + t.Minute()
		switch {
		case mins >= 4*60 && mins < 9*60+30:
			return "미국 프리"
		case mins >= 9*60+30 && mins < 16*60:
			return "미국 정규장"
		case mins >= 16*60 && mins < 20*60:
			return "미국 애프터"
		default:
			return "미확인"
		}
	default:
		return "미확인"
	}
}

// KRRegularSessionOpen reports whether the KRX regular session is open at
// now. The movers refresh and the Fillwire tape poll only while it is open;
// outside it the board renders the last snapshot once with no polling.
func KRRegularSessionOpen(now time.Time) bool {
	return currentSessionAt("kr", now) == "KRX 정규장"
}

// storedSession renders the frozen stored-run session label. Past runs never
// change: this derives only from the run's market/session, never the
// current clock.
func storedSession(run *autotrader.ScoringRun) string {
	if run == nil {
		return "미확인"
	}
	return storedLabel(run.Market, run.Session)
}

// storedLabel is the market/session core of storedSession, usable for run
// summaries in the picker.
func storedLabel(market, session string) string {
	normalized := strings.ToLower(strings.TrimSpace(session))
	switch market {
	case "kr":
		switch normalized {
		case "regular", "krx_regular", "krxregular":
			return "KRX 정규장"
		case "pre_regular", "nxt_pre", "nxtpre":
			return "NXT 프리"
		case "post_regular", "nxt_post", "nxtpost":
			return "NXT 애프터"
		case "krx_after", "krxafter":
			return "KRX 애프터"
		case "nxt_overlap", "nxtoverlap":
			return "NXT 오버랩"
		case "continuous":
			return "상시 거래"
		case "closed":
			return "장 종료"
		default:
			if normalized == "" {
				return "미확인"
			}
			return label(session)
		}
	case "us":
		switch normalized {
		case "pre_regular", "us_pre", "uspre":
			return "미국 프리"
		case "regular", "us_regular", "usregular":
			return "미국 정규장"
		case "post_regular", "us_post", "uspost":
			return "미국 애프터"
		case "us_day", "usday":
			return "미국 데이"
		case "continuous":
			return "상시 거래"
		case "closed":
			return "장 종료"
		default:
			if normalized == "" {
				return "미확인"
			}
			return label(session)
		}
	case "upbit", "binance":
		if normalized == "continuous" || normalized == "" {
			return "상시 거래"
		}
		return label(session)
	default:
		if normalized == "" {
			return "미확인"
		}
		return label(session)
	}
}

// cutoffHM renders the cutoff as KST HH:MM for the compact stored header
// (e.g. "KRX 정규장 14:34").
func cutoffHM(t time.Time) string {
	return t.In(kst).Format("15:04")
}

// priceBasisValue renders the price-basis value without a prefix for the
// "점수에 쓴 가격 기준:" header line. not_recorded is 미기록.
func priceBasisValue(run *autotrader.ScoringRun) string {
	if run == nil {
		return "미제공"
	}
	if run.PriceBasisAt != nil {
		return date(*run.PriceBasisAt)
	}
	if run.PriceBasisReason == "not_recorded" {
		return "미기록"
	}
	if run.PriceBasisReason != "" {
		return label(run.PriceBasisReason)
	}
	return "미제공"
}

// scoreExcluded reports display-only factors that never enter the score.
func scoreExcluded(_ string) bool {
	return false
}
