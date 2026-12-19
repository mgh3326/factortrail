package board

import (
	"fmt"
	"math/big"
	"sort"
	"strconv"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// Operator-drawn lines (hk 8843). Everything here is pure: a saved line is
// three or fewer (time, price) anchors, placed on the chart's slot axis by
// exact time arithmetic, and its price at any slot is the same exact
// P0 + slope*(slot-slot0) the channel-v1 lines use. The status rows then run
// the same closed-bar rules as the pivot and channel rows (hk 8842).

// drawnRule names the rule the status rows of drawn lines follow.
const drawnRule = "drawn-v1"

// drawnKindLabel is the Korean name of a line kind.
func drawnKindLabel(kind string) string {
	switch kind {
	case predictions.KindHorizontal:
		return "수평선"
	case predictions.KindTrend:
		return "추세선"
	case predictions.KindChannel:
		return "채널"
	case predictions.KindBox:
		return "박스"
	}
	return kind
}

// drawnShape is one saved line placed on the slot axis.
type drawnShape struct {
	Row   predictions.LineRow
	Lines []drawnLine
	// Box is a support/resistance zone drawn by two corners (a practice line).
	Box *drawnBox
	// Start is the slot of the bar the line was saved in: only bars that
	// closed after it count for a crossing, so a line never claims a breakout
	// the operator had already seen when drawing it.
	Start int
}

type drawnBox struct {
	From, To    int
	Top, Bottom *big.Rat
}

// drawnLine is one price line of a shape. Role is "line" for a horizontal or
// trend line and "upper" or "lower" for the two sides of a channel.
type drawnLine struct {
	Role string
	Line priceLine
	// From is the slot the line is drawn from; every line runs to the right edge.
	From int
}

// slotAxis maps times to slots of a continuous (crypto) chart: slot i opens
// at First + i*Step.
type slotAxis struct {
	First time.Time
	Step  time.Duration
}

// Slot is the slot of a time that falls on a bar open; ok is false for a time
// between two bars.
func (a slotAxis) Slot(t time.Time) (int, bool) {
	d := t.Sub(a.First)
	if d%a.Step != 0 {
		return 0, false
	}
	return int(d / a.Step), true
}

// SlotOf is the slot of the bar a time falls in (floor).
func (a slotAxis) SlotOf(t time.Time) int {
	d := t.Sub(a.First)
	k := int(d / a.Step)
	if d < 0 && d%a.Step != 0 {
		k--
	}
	return k
}

// drawnAt is the time a line starts being judged: replay_as_of when the line
// is a replay line, practice_cursor_at when it is a practice line, otherwise
// its saved created_at.
func drawnAt(row predictions.LineRow) time.Time {
	if row.ReplayAsOf != nil {
		return *row.ReplayAsOf
	}
	if row.PracticeCursorAt != nil {
		return *row.PracticeCursorAt
	}
	return row.CreatedAt
}

// placeDrawn places one saved line on the axis. ok is false when an anchor
// does not fall on a bar open of this chart or a price is not an exact
// decimal; such a line is not judged.
func placeDrawn(row predictions.LineRow, axis slotAxis) (drawnShape, bool) {
	shape := drawnShape{Row: row, Start: axis.SlotOf(drawnAt(row))}
	if len(row.Anchors) != drawnAnchorCount(row.Kind) {
		return shape, false
	}
	slots := make([]int, len(row.Anchors))
	prices := make([]*big.Rat, len(row.Anchors))
	for i, a := range row.Anchors {
		slot, ok := axis.Slot(a.At)
		price, okP := exactPrice(a.Price)
		if !ok && row.PracticeCursorAt != nil {
			slot, ok = axis.SlotOf(a.At), true
		}
		if !ok || !okP {
			return shape, false
		}
		slots[i], prices[i] = slot, price
	}
	switch row.Kind {
	case predictions.KindHorizontal:
		shape.Lines = []drawnLine{{Role: "line", Line: priceLine{Idx0: slots[0], P0: prices[0], Slope: new(big.Rat)}, From: 0}}
	case predictions.KindTrend:
		if slots[1] == slots[0] {
			return shape, false
		}
		shape.Lines = []drawnLine{{Role: "line", Line: lineThrough(slots[0], prices[0], slots[1], prices[1]), From: slots[0]}}
	case predictions.KindChannel:
		if slots[1] == slots[0] {
			return shape, false
		}
		base := lineThrough(slots[0], prices[0], slots[1], prices[1])
		parallel := priceLine{Idx0: slots[2], P0: prices[2], Slope: base.Slope}
		cmp := prices[2].Cmp(base.At(slots[2]))
		if cmp == 0 {
			return shape, false
		}
		// A third anchor above the base line puts the parallel on the upper side.
		upper, lower := parallel, base
		if cmp < 0 {
			upper, lower = base, parallel
		}
		from := min(slots[0], slots[1], slots[2])
		shape.Lines = []drawnLine{{Role: "upper", Line: upper, From: from}, {Role: "lower", Line: lower, From: from}}
	case predictions.KindBox:
		if !row.Anchors[0].At.Before(row.Anchors[1].At) {
			return shape, false
		}
		top, bottom := prices[0], prices[1]
		if top.Cmp(bottom) < 0 {
			top, bottom = bottom, top
		}
		if top.Cmp(bottom) == 0 {
			return shape, false
		}
		shape.Box = &drawnBox{From: slots[0], To: slots[1], Top: top, Bottom: bottom}
	default:
		return shape, false
	}
	return shape, true
}

func drawnAnchorCount(kind string) int {
	if kind == predictions.KindBox {
		return 2
	}
	return predictions.AnchorCount(kind)
}

func lineThrough(s0 int, p0 *big.Rat, s1 int, p1 *big.Rat) priceLine {
	slope := new(big.Rat).Sub(p1, p0)
	slope.Quo(slope, big.NewRat(int64(s1-s0), 1))
	return priceLine{Idx0: s0, P0: p0, Slope: slope}
}

// jDrawn is a saved line as the browser draws it: one segment per price line.
type jDrawn struct {
	ID    int64        `json:"id"`
	Kind  string       `json:"kind"`
	Title string       `json:"title"`
	Segs  []jDrawnSeg  `json:"segs"`
	Pts   []jDrawnAnch `json:"anchors"`
	Box   *jDrawnBox   `json:"box,omitempty"`
}

type jDrawnBox struct {
	T1     int64   `json:"t1"`
	T2     int64   `json:"t2"`
	Top    float64 `json:"top"`
	Bottom float64 `json:"bottom"`
}

type jDrawnSeg struct {
	Role  string  `json:"role"`
	T1    int64   `json:"t1"`
	Y1    float64 `json:"y1"`
	T2    int64   `json:"t2"`
	Y2    float64 `json:"y2"`
	Label string  `json:"label"`
}

type jDrawnAnch struct {
	T int64   `json:"t"`
	Y float64 `json:"y"`
}

// drawnTitle names a line for the chart and the status panel.
func drawnTitle(row predictions.LineRow) string {
	name := "그린 선 #" + strconv.FormatInt(row.ID, 10) + " " + drawnKindLabel(row.Kind)
	if row.Label != nil && *row.Label != "" {
		name += " · " + *row.Label
	}
	return name
}

// bothWays judges a horizontal or trend line in each direction: a close above
// and a close below are both reported, because the line has no side of its
// own. Price, last close and the forming bar do not depend on the direction.
// The rows of a channel use the one direction each side means (above the
// upper line, below the lower), as channel-v1 does.
func (p statusPanel) bothWays(name, kind string, line func(int) *big.Rat, start int) chartStatusRow {
	row := p.row(name, kind, line, true, start)
	up := lineStatus(line, true, start, p.closed, p.forming)
	down := lineStatus(line, false, start, p.closed, p.forming)
	row.Cross = "돌파 없음"
	switch upText, downText := p.crossCore(up, true), p.crossCore(down, false); {
	case upText != "" && downText != "":
		row.Cross = upText + " / " + downText
	case upText != "":
		row.Cross = upText
	case downText != "":
		row.Cross = downText
	}
	if up.Unknown > 0 {
		row.Cross += p.unknownNote(up)
	}
	return row
}

// addDrawnLines appends the status rows and the drawn segments of the saved
// lines. n is the number of slots; slotTime is the chart's slot-to-time map.
// A line whose anchors do not fall on this chart's bar opens is counted in a
// note and left out, never judged.
func addDrawnLines(v *chartView, d *chartData, panel statusPanel, rows []predictions.LineRow, axis slotAxis, n int, slotTime func(int) time.Time, currency string) {
	ordered := append([]predictions.LineRow(nil), rows...)
	sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].ID < ordered[j].ID })
	skipped, offscreen, windowLimited := 0, 0, 0
	for _, row := range ordered {
		shape, ok := placeDrawn(row, axis)
		if !ok {
			skipped++
			continue
		}
		title := drawnTitle(row)
		if shape.Start < 0 {
			windowLimited++
		}
		jd := jDrawn{ID: row.ID, Kind: row.Kind, Title: title, Segs: []jDrawnSeg{}}
		drew := false
		if box := shape.Box; box != nil {
			from, to := max(box.From, 0), min(box.To, n-1)
			if from <= to {
				t1, t2 := slotTime(from).Unix(), slotTime(to).Unix()
				if row.PracticeCursorAt != nil {
					t1 = max(slotTime(0).Unix(), row.Anchors[0].At.Unix())
					t2 = min(slotTime(n-1).Unix(), row.Anchors[1].At.Unix())
				}
				if t1 <= t2 {
					jd.Box = &jDrawnBox{T1: t1, T2: t2, Top: ratFloat(box.Top), Bottom: ratFloat(box.Bottom)}
					drew = true
				}
			}
		}
		for _, dl := range shape.Lines {
			from := max(dl.From, 0)
			if from > n-1 {
				continue
			}
			end := dl.Line.At(n - 1)
			label := title
			if dl.Role != "line" {
				label += " " + map[string]string{"upper": "상단", "lower": "하단"}[dl.Role]
			}
			jd.Segs = append(jd.Segs, jDrawnSeg{
				Role: dl.Role, T1: slotTime(from).Unix(), Y1: ratFloat(dl.Line.At(from)), T2: slotTime(n - 1).Unix(), Y2: ratFloat(end), Label: label,
			})
			if v.Practice != nil {
				created := drawnAt(row)
				if row.PracticeCursorAt != nil {
					created = row.PracticeCursorAt.Add(axis.Step)
				}
				v.Practice.Fakeout.addLine(row, dl, n-1, v.Practice.Fakeout.cutoff, created)
			}
			drew = true
		}
		if !drew {
			offscreen++
		}
		for _, a := range row.Anchors {
			if row.PracticeCursorAt != nil {
				if price, ok := exactPrice(a.Price); ok && !a.At.Before(slotTime(0)) && !a.At.After(slotTime(n-1)) {
					jd.Pts = append(jd.Pts, jDrawnAnch{T: a.At.Unix(), Y: ratFloat(price)})
				}
			} else if slot, ok := axis.Slot(a.At); ok && slot >= 0 && slot <= n-1 {
				if price, ok := exactPrice(a.Price); ok {
					jd.Pts = append(jd.Pts, jDrawnAnch{T: slotTime(slot).Unix(), Y: ratFloat(price)})
				}
			}
		}
		if drew || len(jd.Pts) > 0 {
			d.Drawn = append(d.Drawn, jd)
		}
		if box := shape.Box; box != nil {
			v.StatusRows = append(v.StatusRows,
				panel.row(title+" 상단 ("+drawnRule+")", "drawn-box-top", func(int) *big.Rat { return box.Top }, true, shape.Start),
				panel.row(title+" 하단 ("+drawnRule+")", "drawn-box-bottom", func(int) *big.Rat { return box.Bottom }, false, shape.Start))
		}
		for _, dl := range shape.Lines {
			switch dl.Role {
			case "upper":
				v.StatusRows = append(v.StatusRows, panel.row(title+" 상단 ("+drawnRule+")", "drawn-upper", dl.Line.At, true, shape.Start))
			case "lower":
				v.StatusRows = append(v.StatusRows, panel.row(title+" 하단 ("+drawnRule+")", "drawn-lower", dl.Line.At, false, shape.Start))
			default:
				v.StatusRows = append(v.StatusRows, panel.bothWays(title+" ("+drawnRule+")", "drawn-"+row.Kind, dl.Line.At, shape.Start))
			}
		}
	}
	if skipped > 0 {
		v.Notes = append(v.Notes, fmt.Sprintf("그린 선 %d개는 앵커 시각이 이 차트의 봉 시작과 맞지 않아 표시하지도 판단하지도 않았습니다", skipped))
	}
	if windowLimited > 0 {
		v.Notes = append(v.Notes, fmt.Sprintf("그린 선 %d개는 저장 시각이 이 차트 구간보다 앞서, 구간 앞의 봉은 판단에서 빠졌습니다(구간 한정 결과: 그 전에 돌파가 있었어도 여기에는 나오지 않음)", windowLimited))
	}
	if offscreen > 0 {
		v.Notes = append(v.Notes, fmt.Sprintf("그린 선 %d개는 앵커가 이 차트 구간 뒤쪽이라 그리지 않았습니다(상태 표에는 있음)", offscreen))
	}
}
