package board

import (
	"fmt"
	"math/big"
)

// Stored pattern statistics as expected value and sizing (hk 9123). The
// expected value is the stored expectancy_r, already net of cost. The
// quarter-Kelly size is 0.25 × max(0, expectancy_r / median planned RR) as a
// percent of capital, capped at 2%. Every figure is a historical statistic of
// the pattern kind and direction, not a forecast.

// patternMinSample is the smallest stored sample a size is shown for.
const patternMinSample = 100

// patternKellyCapPercent caps the quarter-Kelly size, in percent of capital.
const patternKellyCapPercent = 2

// patternStatNote is the Korean tooltip shown on every stored-statistic cell.
const patternStatNote = "과거 패턴 통계이며 예측이 아닙니다"

// patternStopStat is the stored expectancy (R, after cost) and median planned
// reward/risk of one stop width.
type patternStopStat struct {
	expectancy, rr *big.Rat
}

// patternStatNumber parses an optional stored decimal; nil when absent or
// unparsable, so a missing input never turns into a number.
func patternStatNumber(value *string) *big.Rat {
	if value == nil {
		return nil
	}
	parsed, ok := parsePatternRat(*value)
	if !ok {
		return nil
	}
	return parsed
}

// patternEVText formats a stored expectancy in R with two decimals.
func patternEVText(ev *big.Rat) string {
	if ev == nil {
		return "—"
	}
	text := ev.FloatString(2)
	if text == "-0.00" {
		text = "0.00"
	}
	return text + "R"
}

// patternSampleText is the gate message shown instead of a size or value when
// the stored sample is too small.
func patternSampleText(sample int64) string {
	return fmt.Sprintf("표본 부족 (%d)", sample)
}

// patternQuarterKellyText is the 1/4 Kelly size of one stop width as a percent
// of capital. A missing input shows "—" first; a thin sample, then a
// non-positive expectancy, replace the size, so a positive size never comes
// from missing or unsupported data.
func patternQuarterKellyText(sample int64, ev, rr *big.Rat) string {
	if ev == nil || rr == nil || rr.Sign() <= 0 {
		return "—"
	}
	if sample < patternMinSample {
		return patternSampleText(sample)
	}
	if ev.Sign() <= 0 {
		return "우위 없음"
	}
	size := new(big.Rat).Quo(ev, rr)
	size.Mul(size, big.NewRat(1, 4))
	percent := new(big.Rat).Mul(size, big.NewRat(100, 1))
	if percent.Cmp(big.NewRat(patternKellyCapPercent, 1)) > 0 {
		return fmt.Sprintf("%d.00%% (상한)", patternKellyCapPercent)
	}
	return percent.FloatString(2) + "%"
}

// patternStopLine shows the tight and wide stop values on one line.
func patternStopLine(tight, wide string) string {
	return "좁음 " + tight + " · 넓음 " + wide
}

// patternStatTitle is the tooltip of a stored-statistic cell: the disclaimer
// and the sample it rests on.
func patternStatTitle(sample int64) string {
	return patternStatNote + " · 표본 n=" + fmt.Sprint(sample)
}

// patternStatCells fills the expectancy and 1/4 Kelly cells of a screener row.
func patternStatCells(stat *patternStatValues) (ev, kelly, title string) {
	if stat == nil {
		return "—", "—", ""
	}
	ev = patternStopLine(patternEVText(stat.tight.expectancy), patternEVText(stat.wide.expectancy))
	kelly = patternStopLine(
		patternQuarterKellyText(stat.sample, stat.tight.expectancy, stat.tight.rr),
		patternQuarterKellyText(stat.sample, stat.wide.expectancy, stat.wide.rr),
	)
	return ev, kelly, patternStatTitle(stat.sample)
}
