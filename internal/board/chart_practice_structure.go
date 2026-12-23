package board

import (
	"context"
	"math/big"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mgh3326/factortrail/internal/auth"
	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
	"github.com/mgh3326/factortrail/internal/topdown"
)

type structurePracticeStore interface {
	InsertStructurePractice(context.Context, predictions.StructurePracticeRow) error
	ListStructurePractice(context.Context, string, string, string, string, time.Time) ([]predictions.StructurePracticeRow, error)
}

const structureRuleVersion = "structure-v2"

const (
	structureStateKept      = "kept"
	structureStateReview    = "review"
	structureStateOpposite  = "opposite"
	structureStateUndecided = "undecided"
)

var structureStateLabels = map[string]string{
	structureStateKept:      "유지",
	structureStateReview:    "기존 추세 점검",
	structureStateOpposite:  "반대 구조 관찰",
	structureStateUndecided: "보류",
}

type structureView struct {
	Exit, PlanURL, Save  string
	FirstText, LastText  string
	Cursor, CursorText   string
	Session, SessionText string
	Next, NextFive, End  string
	Finish               string
	CanSave, AtEnd       bool
	Message              string
	Form                 structureForm
	Steps                []structureStepView
	Grade                *structureGrade
}

type structureForm struct {
	State, ReferencePrice string
}

type structureStepView struct {
	BarKey                    string
	BarText, StateText        string
	ReferencePrice, SavedText string
}

type structureGradeRow struct {
	BarKey, BarText           string
	State, StateText          string
	Expected, ExpectedText    string
	ResultText                string
	ReferencePrice, SavedText string
	RuleVersion               string
}

type structureGrade struct {
	Rows                             []structureGradeRow
	Steps, Matches, Undecided, Wrong int
	Early, Late                      []string
	EarlyText, LateText              string
}

func structureStateLabel(key string) string {
	if label, ok := structureStateLabels[key]; ok {
		return label
	}
	return key
}

func structureURL(market, symbol, tf, session, cursor string) string {
	q := url.Values{"market": {market}, "symbol": {symbol}, "tf": {tf}, "practice": {"1"}, "structure": {"1"}}
	if session != "" {
		q.Set("session", session)
	}
	if cursor != "" {
		q.Set("cursor", cursor)
	}
	return "/symbol/chart?" + q.Encode()
}

func structureSaveURL(market, symbol, tf, session, cursor string) string {
	return strings.Replace(structureURL(market, symbol, tf, session, cursor), "/symbol/chart?", "/symbol/chart/practice?", 1)
}

// structureBarAt is the time of the bar the request asks for: a new session's
// start, otherwise the cursor. It is zero when the request names neither.
func structureBarAt(q url.Values) time.Time {
	if start := q.Get("start"); start != "" {
		at, err := time.ParseInLocation(practiceDateTime, start, kst)
		if err != nil {
			return time.Time{}
		}
		return at
	}
	seconds, err := strconv.ParseInt(q.Get("cursor"), 10, 64)
	if err != nil {
		return time.Time{}
	}
	return time.Unix(seconds, 0)
}

func (s server) chartStructurePractice(w http.ResponseWriter, r *http.Request, market, symbol, tf string) {
	store, ok := s.practice.(structurePracticeStore)
	if !ok {
		http.NotFound(w, r)
		return
	}
	save := r.Method == http.MethodPost
	now := nowFunc()
	ctx := r.Context()
	product := normalizeChartProduct(market, r.URL.Query().Get("product"))
	p := &structureView{
		Exit:    chartProductLink(market, product, symbol, tf),
		PlanURL: addChartProduct(practiceURL(market, symbol, tf, "", 0), market, product),
	}
	v := chartView{Market: market, Symbol: symbol, TF: tf, Title: symbol + " 구조 연습", Structure: p, Practice: &practiceView{}}
	q := r.URL.Query()
	v.Practice.Venue = q.Get("venue")
	unread := v
	in := s.practiceInput(ctx, &v, now)
	// A plan replay may show a bar older than the current window. Read the window
	// around that bar, so that its link does not open the window's first bar.
	if at := structureBarAt(q); len(in.bars) > 0 && !at.IsZero() && at.Before(in.bars[0].At) {
		span := time.Duration(topdown.MarketDays(market, tf)) * 24 * time.Hour
		v = unread
		in = s.practiceInputUntil(ctx, &v, now, practiceEarlier(at.Add(span/2), now))
	}
	pinnedSave := save && market == "us" && q.Get("venue") != ""
	if pinnedSave && v.Err == "" && (q.Get("venue") != in.venue || len(in.bars) == 0) {
		http.Error(w, practiceReloadCandle, http.StatusConflict)
		return
	}
	v.Practice.Venue = in.venue
	if len(in.bars) == 0 {
		if v.Err == "" {
			v.Err = "연습할 마감 봉이 없습니다."
		}
		status := http.StatusOK
		if save {
			status = http.StatusServiceUnavailable
		}
		s.renderChart(w, r, v, status)
		return
	}
	first, last := in.bars[0], in.bars[len(in.bars)-1]
	p.FirstText, p.LastText = first.At.In(kst).Format(practiceDateTime), last.At.In(kst).Format(practiceDateTime)
	index := practiceStartIndex(len(in.bars))
	sessionAt := time.Time{}
	switch {
	case q.Get("start") != "":
		start, err := time.ParseInLocation(practiceDateTime, q.Get("start"), kst)
		if err != nil || start.Before(first.At) || start.After(last.At) {
			p.Message = "차트 구간 안의 시작 시각을 입력하세요."
		} else {
			index = practiceSnapIndex(in.bars, start)
		}
	case q.Get("cursor") != "":
		if seconds, err := strconv.ParseInt(q.Get("cursor"), 10, 64); err == nil {
			index = practiceSnapIndex(in.bars, time.Unix(seconds, 0))
		}
	}
	cursor := in.bars[index]
	if pinnedSave && practiceBarTime(cursor) != q.Get("cursor") {
		http.Error(w, practiceReloadCandle, http.StatusConflict)
		return
	}
	if q.Get("start") != "" {
		sessionAt = cursor.At
	} else if q.Get("session") != "" {
		if seconds, err := strconv.ParseInt(q.Get("session"), 10, 64); err == nil {
			sessionAt = time.Unix(seconds, 0)
			i := practiceIndex(in.bars, sessionAt)
			if i >= 0 && in.bars[i].At.Equal(sessionAt) {
				sessionAt = in.bars[i].At
			}
		}
	}
	if sessionAt.IsZero() {
		sessionAt = cursor.At
	}
	p.Cursor, p.CursorText = practiceBarTime(cursor), cursor.At.In(kst).Format(practiceDateTime)
	p.Session, p.SessionText = strconv.FormatInt(sessionAt.Unix(), 10), practiceTime(sessionAt)
	p.CanSave = cursor.Known && !cursor.Partial
	p.AtEnd = index == len(in.bars)-1
	p.Save = practiceVenueURL(structureSaveURL(market, symbol, tf, p.Session, p.Cursor), in.venue)
	p.Finish = practiceVenueURL(structureURL(market, symbol, tf, p.Session, p.Cursor)+"&finish=1", in.venue)
	p.PlanURL = practiceVenueURL(practiceJumpURL(market, symbol, tf, cursor), in.venue)
	if index < len(in.bars)-1 {
		link := func(delta int) string {
			next := in.bars[practiceStep(index, len(in.bars), delta)]
			return practiceVenueURL(structureURL(market, symbol, tf, p.Session, practiceBarTime(next)), in.venue)
		}
		p.Next, p.NextFive, p.End = link(1), link(5), link(len(in.bars))
	}

	status := http.StatusOK
	if save {
		r.Body = http.MaxBytesReader(w, r.Body, maxLineForm)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "잘못된 요청입니다.", http.StatusBadRequest)
			return
		}
		state := strings.TrimSpace(r.PostFormValue("state"))
		reference := strings.TrimSpace(r.PostFormValue("reference_price"))
		p.Form = structureForm{State: state, ReferencePrice: reference}
		owner, signedIn := structureOwnerFromContext(ctx)
		referenceOK := reference == ""
		if !referenceOK && len(reference) <= 64 && strings.Trim(reference, "0123456789.") == "" {
			if price, ok := exactPrice(reference); ok && price.Sign() > 0 {
				referenceOK = true
			}
		}
		_, known := structureStateLabels[state]
		switch {
		case !known:
			p.Message, status = "네 가지 상태 중 하나를 고르세요.", http.StatusUnprocessableEntity
		case !p.CanSave || q.Get("cursor") == "" || q.Get("cursor") != p.Cursor:
			p.Message, status = "마감 봉을 확인하세요.", http.StatusUnprocessableEntity
		case !referenceOK:
			p.Message, status = "기준 가격을 확인하세요.", http.StatusUnprocessableEntity
		case !signedIn:
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		default:
			rows, err := store.ListStructurePractice(ctx, owner, market, symbol, tf, sessionAt)
			if err != nil {
				p.Message, status = "구조 연습 기록을 불러오지 못했습니다.", http.StatusServiceUnavailable
				break
			}
			duplicate := false
			for _, row := range rows {
				if row.BarAt.Equal(cursor.At) {
					duplicate = true
					break
				}
			}
			if duplicate {
				p.Message, status = "이미 이 봉의 상태를 기록했습니다.", http.StatusUnprocessableEntity
				break
			}
			row := predictions.StructurePracticeRow{
				Market: market, Symbol: symbol, TF: tf, OwnerEmail: owner,
				SessionStart: sessionAt, BarAt: cursor.At, State: state, ReferencePrice: reference,
				ExpectedState: structureExpectedAtBars(market, tf, in.bars, cursor.At), RuleVersion: structureRuleVersion,
			}
			if err := store.InsertStructurePractice(ctx, row); err != nil {
				p.Message, status = "구조 연습 기록을 저장하지 못했습니다.", http.StatusServiceUnavailable
				break
			}
			http.Redirect(w, r, practiceVenueURL(structureURL(market, symbol, tf, p.Session, p.Cursor), in.venue), http.StatusSeeOther)
			return
		}
	}

	buildPracticeChart(&v, in, index)
	s.loadStructurePractice(ctx, &v, store, market, symbol, tf, sessionAt, in.bars, p.AtEnd || q.Get("finish") == "1")
	s.renderChart(w, r, v, status)
}

func (s server) loadStructurePractice(ctx context.Context, v *chartView, store structurePracticeStore, market, symbol, tf string, sessionAt time.Time, bars []chartBar, finished bool) {
	p := v.Structure
	owner, ok := structureOwnerFromContext(ctx)
	if !ok {
		return
	}
	rows, err := store.ListStructurePractice(ctx, owner, market, symbol, tf, sessionAt)
	if err != nil {
		v.Notes = append(v.Notes, "구조 연습 기록을 불러오지 못했습니다.")
		return
	}
	for _, row := range rows {
		p.Steps = append(p.Steps, structureStepView{
			BarKey: strconv.FormatInt(row.BarAt.Unix(), 10), BarText: practiceTime(row.BarAt),
			StateText: structureStateLabel(row.State), ReferencePrice: row.ReferencePrice, SavedText: practiceTime(row.SavedAt),
		})
	}
	if !finished || len(rows) == 0 {
		return
	}
	grade := &structureGrade{}
	for _, row := range rows {
		expected := row.ExpectedState
		if _, known := structureStateLabels[expected]; !known {
			expected = structureExpectedAtBars(market, tf, bars, row.BarAt)
		}
		item := structureGradeRow{
			BarKey: strconv.FormatInt(row.BarAt.Unix(), 10), BarText: practiceTime(row.BarAt),
			State: row.State, StateText: structureStateLabel(row.State),
			Expected: expected, ExpectedText: structureStateLabel(expected),
			ReferencePrice: row.ReferencePrice, SavedText: practiceTime(row.SavedAt),
			RuleVersion: row.RuleVersion,
		}
		early := row.State == structureStateOpposite && (expected == structureStateKept || expected == structureStateReview)
		late := expected == structureStateOpposite && (row.State == structureStateKept || row.State == structureStateReview)
		switch {
		case row.State == structureStateUndecided:
			grade.Undecided++
			item.ResultText = "보류 (별도)"
		case row.State == expected:
			grade.Matches++
			item.ResultText = "일치"
		default:
			grade.Wrong++
			item.ResultText = "불일치"
			if early {
				item.ResultText = "불일치 · 이른 반대 관찰"
			}
			if late {
				item.ResultText = "불일치 · 늦은 반대 관찰"
			}
		}
		if early {
			grade.Early = append(grade.Early, practiceTime(row.BarAt))
		}
		if late {
			grade.Late = append(grade.Late, practiceTime(row.BarAt))
		}
		grade.Rows = append(grade.Rows, item)
	}
	grade.Steps = len(grade.Rows)
	grade.EarlyText, grade.LateText = "없음", "없음"
	if len(grade.Early) > 0 {
		grade.EarlyText = strings.Join(grade.Early, ", ")
	}
	if len(grade.Late) > 0 {
		grade.LateText = strings.Join(grade.Late, ", ")
	}
	p.Grade = grade
}

func structureOwnerFromContext(ctx context.Context) (string, bool) {
	identity, ok := auth.IdentityFrom(ctx)
	if !ok || strings.TrimSpace(identity.Email) == "" {
		return "", false
	}
	return auth.PrincipalKey(identity.Email), true
}

// structureExpectedAtBars computes the expected state at one bar from bars up
// to that bar only. Later bars are never passed to the detector.
func structureExpectedAtBars(market, tf string, bars []chartBar, barAt time.Time) string {
	i := practiceIndex(bars, barAt)
	if i < 0 || !bars[i].At.Equal(barAt) {
		return structureStateUndecided
	}
	end := bars[i].End
	if end.IsZero() {
		end = barAt.Add(chartMarketStep(market, tf))
	}
	detection, _ := practicePatterns(market, tf, practiceSeriesSession(market, tf, ""), bars[:i+1])
	return structureExpected(detection.Pivots, end)
}

type structureSwing struct {
	kind  string
	price *big.Rat
	at    time.Time
}

// structureExpected applies the rule table to confirmed swings known at asOf.
// Higher high + higher low keeps an upward trend (lower low + lower high keeps
// a downward one). Breaking the last higher low (or lower high) is review.
// Only a higher high and a higher low (mirrored downward), both after the
// break, recover the trend. A confirmed lower high after that break (or higher
// low for a downward trend) is an opposite structure observation. Anything else
// is undecided.
func structureExpected(pivots []chartseries.Pivot, asOf time.Time) string {
	swings := make([]structureSwing, 0, len(pivots))
	for _, p := range pivots {
		if p.Kind != "high" && p.Kind != "low" {
			continue
		}
		if p.ConfirmedAt.IsZero() || p.ConfirmedAt.After(asOf) {
			continue
		}
		price, ok := exactPrice(p.Price)
		if !ok || price.Sign() <= 0 {
			continue
		}
		swings = append(swings, structureSwing{kind: p.Kind, price: price, at: p.At})
	}
	sort.SliceStable(swings, func(i, j int) bool {
		if !swings[i].at.Equal(swings[j].at) {
			return swings[i].at.Before(swings[j].at)
		}
		if swings[i].kind != swings[j].kind {
			return swings[i].kind < swings[j].kind
		}
		return swings[i].price.Cmp(swings[j].price) < 0
	})
	// A single swing repeated across venues counts once.
	deduped := swings[:0]
	for _, swing := range swings {
		if n := len(deduped); n > 0 && deduped[n-1].at.Equal(swing.at) &&
			deduped[n-1].kind == swing.kind && deduped[n-1].price.Cmp(swing.price) == 0 {
			continue
		}
		deduped = append(deduped, swing)
	}
	swings = deduped

	var prevHigh, lastHigh, prevLow, lastLow, refLow, refHigh *big.Rat
	trend, broken, opposite := "", false, false
	var breakAt, lastHighAt, lastLowAt time.Time
	for _, swing := range swings {
		if swing.kind == "high" {
			lastHighAt = swing.at
			if lastHigh != nil {
				prevHigh, lastHigh = lastHigh, swing.price
			} else {
				lastHigh = swing.price
			}
			if trend == "down" && !broken && refHigh != nil && lastHigh.Cmp(refHigh) > 0 {
				broken, opposite, breakAt = true, false, swing.at
			}
			if trend == "up" && broken && !opposite && prevHigh != nil && lastHigh.Cmp(prevHigh) < 0 && swing.at.After(breakAt) {
				opposite = true
			}
			if trend == "down" && !broken && prevHigh != nil && lastHigh.Cmp(prevHigh) < 0 {
				refHigh = lastHigh
			}
		} else {
			lastLowAt = swing.at
			if lastLow != nil {
				prevLow, lastLow = lastLow, swing.price
			} else {
				lastLow = swing.price
			}
			if trend == "up" && !broken && refLow != nil && lastLow.Cmp(refLow) < 0 {
				broken, opposite, breakAt = true, false, swing.at
			}
			if trend == "down" && broken && !opposite && prevLow != nil && lastLow.Cmp(prevLow) > 0 && swing.at.After(breakAt) {
				opposite = true
			}
			if trend == "up" && !broken && prevLow != nil && lastLow.Cmp(prevLow) > 0 {
				refLow = lastLow
			}
		}
		if prevHigh == nil || prevLow == nil {
			continue
		}
		uhh := lastHigh.Cmp(prevHigh) > 0
		ulh := lastHigh.Cmp(prevHigh) < 0
		uhl := lastLow.Cmp(prevLow) > 0
		ull := lastLow.Cmp(prevLow) < 0
		upPair, downPair := uhh && uhl, ulh && ull
		newSinceBreak := lastHighAt.After(breakAt) && lastLowAt.After(breakAt)
		switch trend {
		case "":
			if upPair {
				trend, broken, opposite, refLow, breakAt = "up", false, false, lastLow, time.Time{}
			} else if downPair {
				trend, broken, opposite, refHigh, breakAt = "down", false, false, lastHigh, time.Time{}
			}
		case "up":
			if swing.kind == "low" && opposite && downPair {
				trend, broken, opposite, refHigh, breakAt = "down", false, false, lastHigh, time.Time{}
			} else if broken && upPair && newSinceBreak {
				broken, opposite, refLow, breakAt = false, false, lastLow, time.Time{}
			} else if !broken && upPair {
				refLow = lastLow
			}
		case "down":
			if swing.kind == "high" && opposite && upPair {
				trend, broken, opposite, refLow, breakAt = "up", false, false, lastLow, time.Time{}
			} else if broken && downPair && newSinceBreak {
				broken, opposite, refHigh, breakAt = false, false, lastHigh, time.Time{}
			} else if !broken && downPair {
				refHigh = lastHigh
			}
		}
	}
	switch {
	case trend == "up":
		if opposite {
			return structureStateOpposite
		}
		if broken {
			return structureStateReview
		}
		if prevHigh != nil && prevLow != nil && lastHigh.Cmp(prevHigh) > 0 && lastLow.Cmp(prevLow) > 0 {
			return structureStateKept
		}
	case trend == "down":
		if opposite {
			return structureStateOpposite
		}
		if broken {
			return structureStateReview
		}
		if prevHigh != nil && prevLow != nil && lastHigh.Cmp(prevHigh) < 0 && lastLow.Cmp(prevLow) < 0 {
			return structureStateKept
		}
	}
	return structureStateUndecided
}
