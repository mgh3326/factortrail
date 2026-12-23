package board

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

type jLiquidityLevel struct {
	From  int64   `json:"from_t"`
	Price float64 `json:"y"`
	High  bool    `json:"high"`
	Equal bool    `json:"equal"`
}

type jLiquidityMark struct {
	T    int64 `json:"t"`
	Bull bool  `json:"bull"`
}

func addLiquidity(data *chartData, bars []chartBar, scan liquidityScan) {
	if data == nil {
		return
	}
	for _, level := range scan.levels {
		// Draw from the candle whose close confirmed the level.
		i := practiceIndex(bars, level.from.Add(-time.Nanosecond))
		if i < 0 {
			continue
		}
		price, _ := level.price.Float64()
		data.Liquidity = append(data.Liquidity, jLiquidityLevel{
			From: bars[i].At.Unix(), Price: price, High: level.high, Equal: level.equal,
		})
	}
	for _, sweep := range scan.sweeps {
		data.Sweeps = append(data.Sweeps, jLiquidityMark{T: sweep.at.Unix(), Bull: !sweep.level.high})
	}
}

type liquidityPracticeChoice struct {
	Direction, Side, Level, Entry, Stop, Target string
	Fingerprint                                 string
	Deadline                                    int
	Note                                        string
}

func (sweep liquiditySweep) choice(cursor string) liquidityPracticeChoice {
	side := "롱"
	if sweep.level.high {
		side = "숏"
	}
	choice := liquidityPracticeChoice{
		Direction: sweep.direction(), Side: side, Level: sweep.level.label() + " " + exactDecimal(sweep.level.price),
		Entry: exactDecimal(sweep.entry), Stop: exactDecimal(sweep.stop), Target: exactDecimal(sweep.target),
	}
	fields := []string{
		cursor, choice.Direction, choice.Side, choice.Level, exactDecimal(sweep.level.price),
		practiceTime(sweep.level.from), choice.Entry, choice.Stop, choice.Target,
	}
	choice.Fingerprint = fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%q", fields))))
	return choice
}

func (s server) saveLiquidityPractice(w http.ResponseWriter, r *http.Request, v *chartView, cursor chartBar) int {
	p := v.Practice
	fingerprint := form(r, "liquidity_fingerprint")
	row := predictions.PracticeRow{Market: v.Market, Symbol: v.Symbol, TF: v.TF, CursorAt: cursor.At,
		Kind: predictions.PracticeLiquiditySweep, Direction: form(r, "direction"), Note: form(r, "note")}
	expected := ""
	for _, sweep := range p.liquiditySweeps {
		if sweep.direction() != row.Direction || sweep.target == nil {
			continue
		}
		choice := sweep.choice(p.Cursor)
		row.Stop, row.Target = choice.Stop, choice.Target
		row.Fakeout = &predictions.PracticeFakeoutPlan{
			Boundary: predictions.PracticeBoundary{Kind: row.Kind, Label: choice.Level, Price: exactDecimal(sweep.level.price), CreatedAt: sweep.level.from},
			Entry:    choice.Entry, BreakEven: true,
		}
		expected = choice.Fingerprint
		break
	}
	row.Deadline, _ = strconv.Atoi(form(r, "deadline"))
	if !p.CanSave || p.Cursor != r.URL.Query().Get("cursor") ||
		(row.Direction != "bull" && row.Direction != "bear") ||
		row.Deadline < 1 || row.Deadline > predictions.PracticeMaxDeadline ||
		!utf8.ValidString(row.Note) || utf8.RuneCountInString(row.Note) > 500 {
		p.Message = "스윕 방향과 1차 목표, 관찰 기한을 확인하세요."
		return http.StatusUnprocessableEntity
	}
	if row.Fakeout == nil {
		other := false
		for _, sweep := range p.liquiditySweeps {
			if sweep.direction() != row.Direction && validLiquidityFingerprint(fingerprint) &&
				sweep.choice(p.Cursor).Fingerprint == fingerprint {
				other = true
				break
			}
		}
		if !validLiquidityFingerprint(fingerprint) || other {
			p.Message = "스윕 방향과 1차 목표, 관찰 기한을 확인하세요."
			return http.StatusUnprocessableEntity
		}
		p.Message = "차트 구간이 바뀌어 표시된 계획과 달라졌습니다. 새 계획을 다시 확인하세요."
		return http.StatusConflict
	}
	if !practiceOwner(r, &row) {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return http.StatusUnauthorized
	}
	if fingerprint != expected {
		for i := range p.LiquidityChoices {
			if p.LiquidityChoices[i].Fingerprint == expected {
				p.LiquidityChoices[i].Deadline, p.LiquidityChoices[i].Note = row.Deadline, row.Note
			}
		}
		p.Message = "차트 구간이 바뀌어 표시된 계획과 달라졌습니다. 새 계획을 다시 확인하세요."
		return http.StatusConflict
	}
	if err := s.practice.InsertPractice(r.Context(), row); err != nil {
		p.Message = "연습 기록을 저장하지 못했습니다."
		return http.StatusServiceUnavailable
	}
	http.Redirect(w, r, p.replayURL(v.Market, v.Symbol, v.TF, p.Cursor, 0), http.StatusSeeOther)
	return http.StatusSeeOther
}

func validLiquidityFingerprint(value string) bool {
	return len(value) == 64 && strings.Trim(value, "0123456789abcdef") == ""
}
