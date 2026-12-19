package board

import (
	"encoding/json"
	"math/big"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/predictionscore"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
	"github.com/mgh3326/factortrail/internal/riskreward"
)

// The what-if panel of a plan item (hk 9320): stop and target candidates, R and
// the 1% size. Candidates are read from the bars up to the cutoff with the
// chart's own detectors; only a revealed question adds its evidence spots. The
// panel writes nothing.

const (
	quizSwingLevels = 6   // newest swing highs, and lows, offered
	quizEventLevels = 3   // newest sweeps, blocks and gaps offered per direction
	quizRangeBars   = 120 // bars whose range the sliders span
)

// quizLevel is one candidate price. Long and Short say the price is where the
// rule puts the stop of that side.
type quizLevel struct {
	Price string `json:"p"`
	Name  string `json:"name,omitempty"`
	At    string `json:"at,omitempty"`
	Long  bool   `json:"long,omitempty"`
	Short bool   `json:"short,omitempty"`
	Spot  bool   `json:"spot,omitempty"` // an evidence price, after the reveal
}

// quizLevelSet keeps the first source bar of each price and all its names.
type quizLevelSet []quizLevel

func (set *quizLevelSet) add(l quizLevel) {
	i := slices.IndexFunc(*set, func(have quizLevel) bool { return have.Price == l.Price })
	if i < 0 {
		*set = append(*set, l)
		return
	}
	have := &(*set)[i]
	have.Long, have.Short, have.Spot = have.Long || l.Long, have.Short || l.Short, have.Spot || l.Spot
	if !slices.Contains(strings.Split(have.Name, " · "), l.Name) {
		have.Name += " · " + l.Name
	}
}

// quizLevels are the candidates of bars, the slots up to the cutoff: swing
// highs and lows, sweep wick ends, and order block and FVG edges. The rule
// stops are each detector's own stop: the sweep bar's wick end, the order block
// candle's wick end and the FVG range's far end.
func quizLevels(exchange, tf string, step time.Duration, bars []jBar) []quizLevel {
	n := len(bars)
	if n == 0 {
		return nil
	}
	slotTime := func(slot int) time.Time { return time.Unix(bars[slot].T, 0).UTC() }
	cut := slotTime(n - 1).Add(step)
	series := make([]chartseries.Bar, n)
	chart := make([]chartBar, n)
	exact := make([]obBar, n)
	gaps := make([]fvgBar, n)
	slotOf := make(map[int64]int, n)
	decimals := 0
	for i, b := range bars {
		at, end, known := slotTime(i), slotTime(i).Add(step), b.S == "ok"
		slotOf[b.T] = i
		series[i] = chartseries.Bar{
			Row: chartseries.Row{At: at, Open: b.O, High: b.H, Low: b.L, Close: b.C}, End: end, Complete: known,
		}
		chart[i] = chartBar{At: at, End: end, OpenS: b.O, HighS: b.H, LowS: b.L, CloseS: b.C, Known: known, Follows: i > 0}
		exact[i] = obBar{Closed: true}
		if known {
			o, ok1 := exactPrice(b.O)
			h, ok2 := exactPrice(b.H)
			l, ok3 := exactPrice(b.L)
			c, ok4 := exactPrice(b.C)
			if ok1 && ok2 && ok3 && ok4 {
				exact[i] = obBar{Open: o, High: h, Low: l, Close: c, Closed: true, OK: true}
				decimals = max(decimals, fracDigits(b.O, b.H, b.L, b.C))
			}
		}
		gaps[i] = fvgBar{obBar: exact[i], OpenAt: at, CloseAt: end, Follows: i > 0 && exact[i-1].OK}
	}
	detected := chartseries.Detect(chartseries.Request{Market: "crypto", TF: tf, From: slotTime(0), Until: cut, AsOf: cut}, series).Pivots

	var set quizLevelSet
	add := func(price *big.Rat, at time.Time, name string, long, short bool) {
		if price != nil && price.Sign() > 0 {
			set.add(quizLevel{Price: ratString(price), Name: name, At: quizChipTime(at), Long: long, Short: short})
		}
	}

	// Rule stops come first, so their names lead a merged chip.
	taken := map[bool]int{}
	sweeps := scanLiquidity(exchange, tf, chart, detected, cut).sweeps
	for i := len(sweeps) - 1; i >= 0; i-- {
		bull := !sweeps[i].level.high
		if taken[bull] < quizEventLevels {
			taken[bull]++
			add(sweeps[i].stop, sweeps[i].at, "스윕 꼬리 끝", bull, !bull)
		}
	}

	var pivots []obPivot
	for _, p := range detected {
		slot, inBars := slotOf[p.At.Unix()]
		price, ok := exactPrice(p.Price)
		if !inBars || !ok || p.ConfirmedAt.IsZero() {
			continue
		}
		pivots = append(pivots, obPivot{High: p.Kind == "high", Price: price, BarTime: p.At, Confirmed: p.ConfirmedAt, Idx: slot})
	}

	taken = map[bool]int{}
	blocks := orderBlocksV1(obInput{bars: exact, pivots: pivots, times: slotTime, step: step, tick: obTick(decimals)})
	for i := len(blocks) - 1; i >= 0; i-- {
		ob := blocks[i]
		if ob.State == obStopped || ob.State == obInvalidated || taken[ob.Bull] >= quizEventLevels {
			continue
		}
		taken[ob.Bull]++
		wick := "OB 위 끝"
		if ob.Bull {
			wick = "OB 아래 끝"
		}
		add(ob.Stop, slotTime(ob.Slot), wick, ob.Bull, !ob.Bull)
		add(ob.Top, slotTime(ob.Slot), "OB 박스 상단", false, false)
		add(ob.Bottom, slotTime(ob.Slot), "OB 박스 하단", false, false)
	}

	taken = map[bool]int{}
	found := fairValueGapsV1(gaps, pivots)
	for i := len(found) - 1; i >= 0; i-- {
		g := found[i]
		if !g.First[fvgStopped].IsZero() || taken[g.Bull] >= quizEventLevels {
			continue
		}
		taken[g.Bull]++
		end := "FVG 구간 고점"
		if g.Bull {
			end = "FVG 구간 저점"
		}
		add(g.Stop, g.StopAt, end, g.Bull, !g.Bull)
		topAt, bottomAt := g.From, g.Confirmed.Add(-step)
		if g.Bull {
			topAt, bottomAt = bottomAt, topAt
		}
		add(g.Top, topAt, "FVG 박스 상단", false, false)
		add(g.Bottom, bottomAt, "FVG 박스 하단", false, false)
	}

	// The newest swings by the time of their bar.
	taken = map[bool]int{}
	slices.SortStableFunc(pivots, func(a, b obPivot) int { return b.BarTime.Compare(a.BarTime) })
	for _, p := range pivots {
		if taken[p.High] >= quizSwingLevels {
			continue
		}
		taken[p.High]++
		name := "스윙 저점"
		if p.High {
			name = "스윙 고점"
		}
		add(p.Price, p.BarTime, name, false, false)
	}
	return set
}

func quizChipTime(at time.Time) string {
	return at.In(quizZone).Format("1/2 15:04")
}

// quizSpotLevels are one item's evidence prices, named by the spot numbers of
// quizSpots. Only a revealed view holds evidence.
func quizSpotLevels(items []predictions.QuizItemView, seq int) []quizLevel {
	var out []quizLevel
	n := 0
	for _, item := range items {
		for _, a := range quizAnchors(item.Evidence) {
			n++
			if item.Seq != seq {
				continue
			}
			name := "근거 " + strconv.Itoa(n)
			if a.Label != "" {
				name += " " + a.Label
			}
			for _, price := range []string{a.Price, a.PriceHigh} {
				if price != "" {
					out = append(out, quizLevel{Price: trimDecimal(price), Name: name, Spot: true})
				}
			}
		}
	}
	return out
}

// quizWhatIf is one plan item's panel, and the seed its script reads.
type quizWhatIf struct {
	Item   int    `json:"item"`
	Symbol string `json:"symbol"`
	Base   string `json:"base"`
	Quote  string `json:"quote"`
	// Draft says the panel may fill the item's answer form: before the reveal.
	Draft    bool        `json:"draft,omitempty"`
	From     int64       `json:"from_t,omitempty"` // where the chart box starts
	Decimals int         `json:"decimals"`
	Low      string      `json:"low,omitempty"` // the range of the recent bars
	High     string      `json:"high,omitempty"`
	Last     string      `json:"last,omitempty"` // the newest close up to the cutoff
	LastAt   string      `json:"last_at,omitempty"`
	Entry    string      `json:"entry,omitempty"`
	Stop     string      `json:"stop,omitempty"`
	TP1      string      `json:"tp1,omitempty"`
	TP2      string      `json:"tp2,omitempty"`
	Levels   []quizLevel `json:"levels"`
}

// SeedJSON is embedded as escaped HTML text, like the chart's.
func (w quizWhatIf) SeedJSON() (string, error) {
	body, err := json.Marshal(w)
	return string(body), err
}

// quizPriceRow is one price of the panel.
type quizPriceRow struct{ Name, Label string }

func (quizWhatIf) Rows() []quizPriceRow {
	return []quizPriceRow{{"entry", "진입가"}, {"stop", "손절가"}, {"tp1", "1차 목표"}, {"tp2", "2차 목표"}}
}

var quizQuotes = []string{"FDUSD", "USDT", "USDC", "BTC", "ETH", "BNB", "EUR", "TRY"}

// quizPair splits a quiz symbol into its market, base and quote currency.
func quizPair(symbol string) (market, base, quote string, ok bool) {
	sym, err := predictionscore.ParseSymbol(symbol)
	if err != nil {
		return "", "", "", false
	}
	market = strings.ToLower(sym.Exchange)
	if market == "upbit" {
		quote, base, ok = strings.Cut(sym.ATSymbol, "-")
		return market, base, quote, ok
	}
	for _, q := range quizQuotes {
		if b, cut := strings.CutSuffix(sym.Ticker, q); cut && b != "" {
			return market, b, q, true
		}
	}
	return "", "", "", false
}

// quizWhatIfs is the panel of every plan item, by seq. Before the reveal it is
// built from the bars and the operator's own answer; after it, from the key and
// the item's evidence spots too. chart is nil when there are no bars.
func quizWhatIfs(view predictions.QuizView, chart *quizChart) map[int]*quizWhatIf {
	_, base, quote, ok := quizPair(view.Symbol)
	if !ok {
		return nil
	}
	shared := quizWhatIf{Symbol: view.Symbol, Base: base, Quote: quote, Draft: view.RevealedAt == nil}
	var detected []quizLevel
	if chart != nil && len(chart.history) > 0 {
		exchange, _, _ := strings.Cut(view.Symbol, ":")
		detected = quizLevels(strings.ToLower(exchange), view.TF, predictions.QuizTimeframes[view.TF], chart.history)
		var high, low *big.Rat
		for i := len(chart.history) - 1; i >= 0; i-- {
			b := chart.history[i]
			h, ok1 := exactPrice(b.H)
			l, ok2 := exactPrice(b.L)
			if b.S != "ok" || !ok1 || !ok2 {
				continue
			}
			shared.Decimals = max(shared.Decimals, fracDigits(b.O, b.H, b.L, b.C))
			if shared.Last == "" {
				shared.Last = trimDecimal(b.C)
				shared.LastAt = quizChipTime(time.Unix(b.T, 0))
			}
			if i < len(chart.history)-quizRangeBars {
				continue
			}
			if high == nil || h.Cmp(high) > 0 {
				high, shared.High = h, trimDecimal(b.H)
			}
			if low == nil || l.Cmp(low) < 0 {
				low, shared.Low = l, trimDecimal(b.L)
			}
		}
		shared.From = chart.Bars[max(min(len(chart.history), len(chart.Bars)-quizPlanMinWidth), 0)].T
	}

	out := map[int]*quizWhatIf{}
	for _, item := range view.Items {
		if item.Kind != predictions.QuizPlan {
			continue
		}
		w := shared
		w.Item = item.Seq
		levels := slices.Clone(quizLevelSet(detected))
		var a quizStoredAnswer
		if w.Draft {
			for i := range levels {
				levels[i].Name = ""
			}
			if answer, saved := quizLatestAnswer(item); saved && json.Unmarshal(answer.Answer, &a) == nil {
				w.Entry, w.Stop, w.TP1, w.TP2 = a.Entry, a.Stop, a.TP1, a.TP2
			}
			if w.Entry == "" {
				w.Entry = w.Last
			}
		} else {
			var k quizPlanKey
			if json.Unmarshal(item.AnswerKey, &k) == nil {
				w.Entry, w.Stop, w.TP1, w.TP2 = k.Entry, k.Stop, k.TP1, k.TP2
			}
			for _, l := range quizSpotLevels(view.Items, item.Seq) {
				levels.add(l)
			}
		}
		for _, price := range []*string{&w.Entry, &w.Stop, &w.TP1, &w.TP2} {
			*price = trimDecimal(*price)
			w.Decimals = max(w.Decimals, fracDigits(*price))
		}
		for _, l := range levels {
			w.Decimals = max(w.Decimals, fracDigits(l.Price))
		}
		w.Decimals = min(w.Decimals, 8)
		w.Levels = levels
		out[item.Seq] = &w
	}
	return out
}

// quizMoney writes an amount of the quote currency.
func quizMoney(v *big.Rat, quote string) string {
	digits := 2
	switch quote {
	case "KRW":
		digits = 0
	case "BTC", "ETH", "BNB":
		digits = 8
	}
	return grouped(trimDecimal(v.FloatString(digits)))
}

// quizSize uses the chart's cost and lot rules and the board's risk limits.
func (s server) quizSize(w http.ResponseWriter, r *http.Request) {
	type sizeResponse struct {
		Text            string `json:"text"`
		ExposurePercent string `json:"exposurePercent,omitempty"`
		LossPercent     string `json:"lossPercent,omitempty"`
		RiskWarning     string `json:"riskWarning,omitempty"`
	}
	var response sizeResponse
	answer := func(status int, text string) {
		response.Text = text
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(response)
	}
	if !sameOrigin(r) {
		answer(http.StatusForbidden, "다른 사이트에서 수량을 계산할 수 없습니다.")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxPositionForm)
	if err := r.ParseForm(); err != nil {
		answer(http.StatusBadRequest, "수량 계산 요청을 읽을 수 없습니다.")
		return
	}
	market, base, quote, ok := quizPair(r.PostForm.Get("symbol"))
	if !ok {
		answer(http.StatusBadRequest, rrReasonText[riskreward.InvalidMarket])
		return
	}
	number := func(name string) (string, bool) {
		v := quizNumber(r.PostForm.Get(name))
		return v, len(v) <= 80
	}
	entry, ok1 := number("entry")
	stop, ok2 := number("stop")
	target, ok3 := number("target")
	account, ok4 := number("account")
	if !ok1 || !ok2 || !ok3 || !ok4 || account == "" {
		answer(http.StatusBadRequest, rrReasonText[riskreward.InvalidAccount])
		return
	}
	risk := strings.TrimSpace(r.PostForm.Get("risk"))
	percent, err := boardRiskPercent(risk)
	if err != nil {
		answer(http.StatusBadRequest, err.Error())
		return
	}
	out, reason := riskreward.Calculate(riskreward.Input{Market: market, Side: r.PostForm.Get("side"),
		Entry: entry, Stop: stop, Targets: []string{target}, Account: account, RiskPercent: risk})
	if reason != "" {
		answer(http.StatusBadRequest, rrReasonText[reason])
		return
	}
	balance, _ := riskreward.PositiveDecimal(account)
	price, _ := riskreward.PositiveDecimal(entry)
	head := "계좌 " + quizMoney(balance, quote) + " " + quote + "의 " + rrText(percent) + "%인 " + quizMoney(out.Budget, quote) + " " + quote + "까지만 잃으려면 "
	notional := new(big.Rat).Mul(out.Quantity, price)
	response.ExposurePercent = sizingPercent(notional, balance)
	response.LossPercent = sizingPercent(out.Loss, balance)
	response.RiskWarning = boardRiskNote(percent)
	if out.Quantity.Sign() == 0 {
		answer(http.StatusOK, head+"살 수 있는 최소 수량이 없습니다.")
		return
	}
	answer(http.StatusOK, head+"수량은 최대 "+grouped(ratString(out.Quantity))+" "+base+
		", 포지션 금액은 "+quizMoney(notional, quote)+" "+quote+"입니다(왕복 비용 포함).")
}
