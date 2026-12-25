package board

import (
	"math/big"
	"time"
)

// Order block candidates on the chart (hk 8861): Go computes the boxes with
// orderBlocksV1, this file turns them into the JSON the browser draws and the
// rows of the list under the status panel. The browser draws only.

// jOB is one order block box. Times are Unix seconds, prices exact display
// strings with float values only for placing a line. FormedT is the close of
// the engulfing candle: the box exists from then on and is never redrawn.
type jOB struct {
	Practice *practiceBoxPrices `json:"practice,omitempty"`
	Rule     string             `json:"rule"`
	Bull     bool               `json:"bull"`
	// T is the box candle's open, EngulfT the engulfing candle's open and
	// FormedT its close. EndT is the open of the candle that ended the box
	// (stopped, invalidated, expired); zero while live. ToT is where the box is
	// drawn to: EndT, else the last slot.
	T       int64      `json:"t"`
	EngulfT int64      `json:"engulf_t"`
	FormedT int64      `json:"formed_t"`
	EndT    int64      `json:"end_t,omitempty"`
	ToT     int64      `json:"to_t"`
	Top     string     `json:"top"`
	Bottom  string     `json:"bottom"`
	TopY    float64    `json:"top_y"`
	BottomY float64    `json:"bottom_y"`
	Stop    string     `json:"stop"`
	StopY   float64    `json:"stop_y"`
	StopT   int64      `json:"stop_t,omitempty"` // when the stop was reached
	T1      string     `json:"t1,omitempty"`
	T1Y     float64    `json:"t1_y,omitempty"`
	Ladder  []jOBLevel `json:"ladder"`
	State   string     `json:"state"`
	Deepest string     `json:"deepest"` // the deepest ladder state reached, kept after the box ended
	Failed  bool       `json:"failed"`  // invalidated or stopped: drawn faded
	Swept   bool       `json:"swept"`
	Channel bool       `json:"at_channel"`
	Label   string     `json:"label"`
	Title   string     `json:"title"`
	Flags   []string   `json:"flags,omitempty"`
}

type jOBLevel struct {
	Name     string  `json:"name"` // top | mid | bottom
	Percent  int     `json:"pct"`
	P        string  `json:"p"`
	Y        float64 `json:"y"`
	TouchedT int64   `json:"touched_t,omitempty"` // open of the first candle that reached it
}

// chartOBRow is one line of the list under the status panel.
type chartOBRow struct {
	Side, Formed, Box, Stop, T1, State, Flags, Kind string
}

// obChartInput is what the order block rule reads from the chart.
type obChartInput struct {
	bars     []obBar
	pivots   []obPivot
	slotTime func(int) time.Time
	step     time.Duration
	decimals int
	currency string
	tf       string
}

func obTick(decimals int) *big.Rat {
	tick := big.NewRat(1, 1)
	ten := big.NewRat(1, 10)
	for i := 0; i < min(max(decimals, 0), 8); i++ {
		tick.Mul(tick, ten)
	}
	return tick
}

var obStateText = map[string]string{
	obUntouched:   "미진입",
	obTouchedTop:  "상단 진입",
	obTouchedMid:  "중간 진입",
	obTouchedBot:  "하단 진입",
	obStopped:     "손절",
	obInvalidated: "무효(진입 전 이탈)",
	obExpired:     "만료",
}

// addOrderBlocks computes ob-v1 and fills d.OB and the list rows of v.
func addOrderBlocks(v *chartView, d *chartData, in obChartInput) {
	blocks := orderBlocksV1(obInput{bars: in.bars, pivots: in.pivots, times: in.slotTime, step: in.step, tick: obTick(in.decimals)})
	if len(blocks) == 0 {
		return
	}
	show := func(r *big.Rat) string { return displayNumber(ratString(r), in.currency, displayPrice) }
	unix := func(t time.Time) int64 {
		if t.IsZero() {
			return 0
		}
		return t.Unix()
	}
	for _, ob := range blocks {
		side, support := "저항", "상승 봉이 하락 봉에 감싸임"
		if ob.Bull {
			side, support = "지지", "하락 봉이 상승 봉에 감싸임"
		}
		j := jOB{
			Rule: obRule, Bull: ob.Bull, T: in.slotTime(ob.Slot).Unix(), EngulfT: in.slotTime(ob.Engulf).Unix(), FormedT: ob.FormedAt.Unix(),
			EndT: unix(ob.EndAt), Top: show(ob.Top), Bottom: show(ob.Bottom), TopY: ratFloat(ob.Top), BottomY: ratFloat(ob.Bottom),
			Stop: show(ob.Stop), StopY: ratFloat(ob.Stop), State: ob.State, Deepest: touchState(ob),
			Failed: ob.State == obInvalidated || ob.State == obStopped, Swept: ob.Swept, Channel: ob.AtChannel,
		}
		j.ToT = j.EndT
		if j.ToT == 0 {
			j.ToT = d.LastT
		}
		if ob.State == obStopped {
			j.StopT = j.EndT
		}
		if ob.T1 != nil {
			j.T1, j.T1Y = show(ob.T1), ratFloat(ob.T1)
		}
		if v.Practice != nil {
			j.Practice = boxPrices(ob.Top, ob.Bottom, ob.Stop, ob.T1)
		}
		for _, l := range ob.Ladder {
			j.Ladder = append(j.Ladder, jOBLevel{Name: l.Name, Percent: l.Percent, P: show(l.Price), Y: ratFloat(l.Price), TouchedT: unix(l.TouchedAt)})
		}
		sweptName, chanName := "직전 저점 스윕", "채널 하단 겹침"
		if !ob.Bull {
			sweptName, chanName = "직전 고점 스윕", "채널 상단 겹침"
		}
		if ob.Swept {
			j.Flags = append(j.Flags, sweptName)
		}
		if ob.AtChannel {
			j.Flags = append(j.Flags, chanName)
		}
		j.Label = side + " OB · " + obStateText[ob.State]
		if ob.State == obExpired && j.Deepest != obUntouched {
			j.Label += "(" + obStateText[j.Deepest] + " 후)"
		}
		j.Title = side + " 오더블록 " + obRule + " · " + support + " · 박스 " + j.Bottom + "–" + j.Top + " · 손절 " + j.Stop
		d.OB = append(d.OB, j)
		d.obEdges = append(d.obEdges, zoneEdges{ob.Top, ob.Bottom})
		d.obBlocks = append(d.obBlocks, ob)
	}
	// The list: the last five boxes, newest first.
	for i := len(d.OB) - 1; i >= 0 && len(v.OBRows) < obListRows; i-- {
		j := d.OB[i]
		side := "저항"
		if j.Bull {
			side = "지지"
		}
		row := chartOBRow{
			Kind: map[bool]string{true: "bull", false: "bear"}[j.Bull], Side: side, Formed: chartTime(time.Unix(j.FormedT, 0), in.tf) + " KST 형성",
			Box: j.Bottom + " – " + j.Top, Stop: j.Stop, T1: "확정 스윙 없음", State: obStateText[j.State], Flags: "—",
		}
		if j.T1 != "" {
			row.T1 = j.T1
		}
		if j.State == obExpired && j.Deepest != obUntouched {
			row.State += "(" + obStateText[j.Deepest] + " 후)"
		}
		if j.EndT != 0 {
			row.State += " · " + chartTime(time.Unix(j.EndT, 0), in.tf) + " KST 봉"
		}
		if len(j.Flags) > 0 {
			row.Flags = ""
			for k, f := range j.Flags {
				if k > 0 {
					row.Flags += " · "
				}
				row.Flags += f
			}
		}
		v.OBRows = append(v.OBRows, row)
	}
}

// obListRows is how many boxes the list under the status panel shows.
const obListRows = 5
