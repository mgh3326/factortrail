package board

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

// upbitSnapshotLimit is the rows per Upbit ranking the board asks AT for.
const upbitSnapshotLimit = 20

// coinTemperatureWindow is how many days back the coin temperature read looks
// for the previous settled session.
const coinTemperatureWindow = 7

// maxKrwExpandedDigits bounds work when a provider sends an exponent price.
const maxKrwExpandedDigits = 128

// UpbitResearchClient is the board's authenticated boundary to AT's Upbit KRW
// coin reads (hk 8772 temperature and snapshot, hk 8773 signals and benchmarks).
// Every call is a read; the board never asks AT to capture anything.
type UpbitResearchClient interface {
	UpbitMarketSnapshot(context.Context, int) (autotrader.UpbitMarketSnapshot, error)
	CoinMarketTemperatures(context.Context, string, string) (autotrader.CoinTemperatures, error)
	CoinSignals(context.Context, string) (autotrader.CoinSignals, error)
	CoinBenchmarkCompare(context.Context, string, string, string) (autotrader.KRBenchmarkComparison, error)
}

// WithUpbitResearch wires the Upbit coin panels on the 오늘 움직임 → 업비트 tab.
// Without it the tab keeps naming the missing source.
func WithUpbitResearch(client UpbitResearchClient) Option {
	return func(s *server) { s.upbitResearch = client }
}

// coinBenchmarkProviders are the external coin benchmarks, in display order.
// Toss has no coin capture (AT records "unsupported"), so it is not queried.
var coinBenchmarkProviders = []string{"quantus_signals", "tradingview_screener"}

var coinPresets = []krPresetView{
	{ID: "high52", Name: "52주 신고가"},
	{ID: "vol", Name: "거래량 급증"},
	{ID: "rs", Name: "상대강도"},
}

var coinSignalNames = map[string]string{"high52": "52주 신고가", "vol": "거래량 급증", "rs": "상대강도"}

// coinComponents are the five temperature components plus the composite, in the
// order the card shows them.
var coinComponents = []struct {
	Name  string
	Value func(autotrader.CoinTemperatureSession) json.Number
}{
	{"종합 온도", func(s autotrader.CoinTemperatureSession) json.Number { return s.Composite }},
	{"장기 추세", func(s autotrader.CoinTemperatureSession) json.Number { return s.LongTrend }},
	{"단기 추세", func(s autotrader.CoinTemperatureSession) json.Number { return s.ShortTrend }},
	{"상승 비율", func(s autotrader.CoinTemperatureSession) json.Number { return s.RisingShare }},
	{"52주 고점 근접", func(s autotrader.CoinTemperatureSession) json.Number { return s.NearHigh }},
	{"과열−과매도", func(s autotrader.CoinTemperatureSession) json.Number { return s.OverheatMinusOversold }},
}

// coinPanel is the Upbit tab's analysis block. Session is the latest settled
// UTC daily bar the signals and benchmarks are read for.
type coinPanel struct {
	Session          string
	Preset           string
	Presets          []krPresetView
	Temperature      coinTemperatureView
	TemperatureError string
	Signals          []coinSignalView
	SignalTotal      int
	SignalError      string
	Benchmarks       []coinBenchmarkColumn
}

type coinTemperatureView struct {
	PreviousDate, LatestDate string
	Rows                     []coinTempRow
}

type coinTempRow struct{ Name, Previous, Latest, Change string }

type coinSignalView struct{ Symbol, Name, Exchange, Signal, Stage, Captured string }

type coinBenchmarkColumn struct {
	Name, Basis, Comparable, Error string
	View                           *krBenchmarkView
}

// upbitMoversView is the ranking the on-demand Upbit button fetches.
type upbitMoversView struct {
	Limit                           int
	Published, Received, SnapshotID string
	Error, Empty                    bool
	Message                         string
	Tables                          []upbitRankTable
}

type upbitRankTable struct {
	Title string
	Rows  []upbitRankRowView
}

type upbitRankRowView struct {
	Rank                               int
	Symbol, Name, Price, Change, Value string
	ProviderAt, ReceivedAt             string
}

func (s server) upbitSnapshot(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Referrer-Policy", "same-origin")
	if !sameOrigin(r) {
		http.Error(w, "잘못된 요청입니다.", http.StatusForbidden)
		return
	}
	view := upbitMoversView{Limit: upbitSnapshotLimit}
	if s.upbitResearch == nil {
		view.Error, view.Message = true, "업비트 자료가 연결되지 않았습니다."
	} else if data, err := s.upbitResearch.UpbitMarketSnapshot(r.Context(), upbitSnapshotLimit); err != nil {
		view.Error, view.Message = true, "업비트 순위를 가져오지 못했습니다. 잠시 후 다시 시도해 주세요."
	} else {
		view = buildUpbitSnapshotView(data, upbitSnapshotLimit)
	}
	s.render(w, r, "upbit-snapshot-panel", view, http.StatusOK)
}

// loadCoinPanel reads the analysis block for the latest settled UTC session.
func (s server) loadCoinPanel(ctx context.Context, preset string) *coinPanel {
	day := coinSessionDay(nowFunc())
	panel := &coinPanel{Session: day, Preset: validCoinPreset(preset), Presets: coinPresets}
	from := mustDay(day).AddDate(0, 0, -coinTemperatureWindow).Format(time.DateOnly)
	if temps, err := s.upbitResearch.CoinMarketTemperatures(ctx, from, day); err != nil {
		panel.TemperatureError = "코인 시장 온도 자료를 불러오지 못했습니다."
	} else {
		panel.Temperature = buildCoinTemperature(temps.Sessions, day)
	}
	if signals, err := s.upbitResearch.CoinSignals(ctx, day); err != nil {
		panel.SignalError = "코인 확정 신호 자료를 불러오지 못했습니다."
	} else {
		panel.Signals = buildCoinSignals(signals.Signals)
		panel.SignalTotal = signals.Total
	}
	for _, provider := range coinBenchmarkProviders {
		panel.Benchmarks = append(panel.Benchmarks, s.coinBenchmark(ctx, provider, panel.Preset, day))
	}
	return panel
}

func (s server) coinBenchmark(ctx context.Context, provider, preset, day string) coinBenchmarkColumn {
	column := coinBenchmarkColumn{Name: coinBenchmarkProviderLabel(provider), Basis: coinBenchmarkBasisLabel(provider)}
	result, err := s.upbitResearch.CoinBenchmarkCompare(ctx, provider, preset, day)
	if err != nil {
		column.Error = coinBenchmarkErrorText(err)
		return column
	}
	column.View = buildCoinBenchmarkView(result)
	if result.BenchmarkComparable != nil {
		column.Comparable = fmt.Sprintf("업비트 KRW 비교 가능 관측 %d종목", *result.BenchmarkComparable)
	}
	return column
}

// coinSessionDay is the latest settled UTC daily bar. The current UTC day's bar
// is not closed yet and AT builds sessions only from closed bars, so the
// previous UTC date is the newest session with a settled result.
func coinSessionDay(now time.Time) string {
	return now.UTC().AddDate(0, 0, -1).Format(time.DateOnly)
}

func mustDay(value string) time.Time {
	day, _ := time.Parse(time.DateOnly, value)
	return day
}

func validCoinPreset(value string) string {
	for _, preset := range coinPresets {
		if preset.ID == value {
			return value
		}
	}
	return coinPresets[0].ID
}

// buildCoinTemperature picks the latest settled session on or before day and the
// one before it, so the card shows yesterday → today with a change column.
func buildCoinTemperature(sessions []autotrader.CoinTemperatureSession, day string) coinTemperatureView {
	eligible := make([]autotrader.CoinTemperatureSession, 0, len(sessions))
	for _, session := range sessions {
		if session.SessionDate <= day {
			eligible = append(eligible, session)
		}
	}
	sort.Slice(eligible, func(i, j int) bool { return eligible[i].SessionDate < eligible[j].SessionDate })
	view := coinTemperatureView{PreviousDate: "—", LatestDate: "—"}
	n := len(eligible)
	if n == 0 {
		return view
	}
	latest := eligible[n-1]
	view.LatestDate = latest.SessionDate
	var previous *autotrader.CoinTemperatureSession
	if n > 1 {
		previous = &eligible[n-2]
		view.PreviousDate = previous.SessionDate
	}
	for _, component := range coinComponents {
		row := coinTempRow{Name: component.Name, Previous: "—", Latest: componentText(component.Value(latest)), Change: "—"}
		if previous != nil {
			row.Previous = componentText(component.Value(*previous))
			if now, okNow := numberValue(component.Value(latest)); okNow {
				if before, okBefore := numberValue(component.Value(*previous)); okBefore {
					row.Change = fmt.Sprintf("%+.1f", now-before)
				}
			}
		}
		view.Rows = append(view.Rows, row)
	}
	return view
}

func buildCoinSignals(signals []autotrader.CoinSignal) []coinSignalView {
	views := make([]coinSignalView, 0, len(signals))
	for _, signal := range signals {
		name := coinSignalNames[signal.Signal]
		if name == "" {
			name = signal.Signal
		}
		views = append(views, coinSignalView{
			Symbol: signal.Symbol, Name: signal.Name, Exchange: coinExchangeLabel(signal.Exchange),
			Signal: name, Stage: signalLabel(signal.Stage), Captured: capturedText(signal.FirstCapturedAt),
		})
	}
	return views
}

func coinExchangeLabel(exchange string) string {
	if exchange == "UPBIT" {
		return "업비트"
	}
	return exchange
}

func capturedText(value string) string {
	at, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return "미확인"
	}
	return upbitTimeText(at)
}

// buildCoinBenchmarkView reuses the KR benchmark view and relabels the provider
// and basis for coins: Quantus COIN is a close-date basis, TradingView coin is
// an approximate live sample on the last settled UTC bar.
func buildCoinBenchmarkView(result autotrader.KRBenchmarkComparison) *krBenchmarkView {
	view := buildKRBenchmarkView(result)
	view.Provider = coinBenchmarkProviderLabel(result.Provider)
	view.Basis = coinBenchmarkBasisLabel(result.Provider)
	return view
}

func coinBenchmarkProviderLabel(provider string) string {
	switch provider {
	case "quantus_signals":
		return "퀀터스 COIN 신호"
	case "tradingview_screener":
		return "TradingView 코인 스크리너"
	default:
		return provider
	}
}

func coinBenchmarkBasisLabel(provider string) string {
	if provider == "tradingview_screener" {
		return "실시간 근사 · 직전 종료 UTC 일봉 기준"
	}
	return "퀀터스 COIN 종가 날짜 기준"
}

// coinBenchmarkErrorText names why a coin comparison has no table. A missing
// capture is not a verdict that the signal was absent, so it is worded as
// unavailable, not as "no match".
func coinBenchmarkErrorText(err error) string {
	var callErr *autotrader.CallError
	if errors.As(err, &callErr) {
		switch {
		case callErr.Status == http.StatusNotFound:
			return "해당 세션의 벤치마크 결과가 아직 없습니다."
		case callErr.Status == http.StatusConflict && callErr.Reason == "session_mismatch":
			return "세션 불일치로 비교할 수 없습니다. 벤치마크 기준 세션과 선택한 세션이 다릅니다."
		case callErr.Status == http.StatusConflict:
			return "장중 수집 또는 세션 확인 불가로 비교할 수 없습니다. 장 마감 후 다시 확인해 주세요."
		}
	}
	return "벤치마크 비교 자료를 불러오지 못했습니다."
}

func buildUpbitSnapshotView(data autotrader.UpbitMarketSnapshot, limit int) upbitMoversView {
	view := upbitMoversView{
		Limit: limit, Published: upbitTimeText(data.PublishedAt),
		Received: upbitTimeText(data.FirstReceivedAt), SnapshotID: data.SnapshotID,
		Tables: []upbitRankTable{
			{Title: "상승률 상위", Rows: upbitRankRows(data.Rankings.Gainers)},
			{Title: "하락률 상위", Rows: upbitRankRows(data.Rankings.Losers)},
			{Title: "거래대금 상위", Rows: upbitRankRows(data.Rankings.TradedValue)},
		},
	}
	view.Empty = true
	for _, table := range view.Tables {
		if len(table.Rows) > 0 {
			view.Empty = false
		}
	}
	return view
}

func upbitRankRows(rows []autotrader.UpbitRankingRow) []upbitRankRowView {
	views := make([]upbitRankRowView, 0, len(rows))
	for i, row := range rows {
		views = append(views, upbitRankRowView{
			Rank: i + 1, Symbol: row.Market, Name: row.KoreanName,
			Price:      krwPriceText(number(row.TradePrice), row.TradePrice.String()),
			Change:     fmt.Sprintf("%+.2f%%", number(row.SignedChangeRate)*100),
			Value:      wonText(number(row.AccTradePrice24h)),
			ProviderAt: upbitTimeText(row.ProviderTime), ReceivedAt: upbitTimeText(row.FirstReceivedAt),
		})
	}
	return views
}

// krwPriceText groups whole-won prices. Sub-won coin prices keep the exchange's
// own decimal text, since grouping would round them away.
func krwPriceText(value float64, raw string) string {
	switch {
	case value == 0:
		return "—"
	case value >= 1:
		integer, fraction, ok := plainDecimalParts(raw)
		if !ok {
			return raw + "원"
		}
		integer = groupedDecimalInteger(integer)
		if fraction != "" {
			return integer + "." + fraction + "원"
		}
		return integer + "원"
	default:
		return raw + "원"
	}
}

// plainDecimalParts writes a decimal, including exponent notation, as integer
// and fractional digits without changing its value or retaining trailing zeros.
func plainDecimalParts(raw string) (integer, fraction string, ok bool) {
	if raw == "" {
		return "", "", false
	}
	exponent := 0
	if i := strings.IndexAny(raw, "eE"); i >= 0 {
		if strings.IndexAny(raw[i+1:], "eE") >= 0 {
			return "", "", false
		}
		var err error
		exponent, err = strconv.Atoi(raw[i+1:])
		if err != nil {
			return "", "", false
		}
		raw = raw[:i]
	}
	sign := ""
	if strings.HasPrefix(raw, "-") || strings.HasPrefix(raw, "+") {
		sign, raw = raw[:1], raw[1:]
	}
	if strings.Count(raw, ".") > 1 {
		return "", "", false
	}
	whole, decimal, _ := strings.Cut(raw, ".")
	if (whole == "" && decimal == "") || len(whole)+len(decimal) > maxKrwExpandedDigits {
		return "", "", false
	}
	if !decimalDigits(whole) || !decimalDigits(decimal) {
		return "", "", false
	}
	if exponent > maxKrwExpandedDigits || exponent < -maxKrwExpandedDigits {
		return "", "", false
	}
	point := len(whole) + exponent
	expandedLength := len(whole) + len(decimal)
	if point <= 0 {
		expandedLength -= point
	} else if point > expandedLength {
		expandedLength = point
	}
	if expandedLength > maxKrwExpandedDigits {
		return "", "", false
	}
	digits := whole + decimal
	switch {
	case point <= 0:
		integer, fraction = "0", strings.Repeat("0", -point)+digits
	case point >= len(digits):
		integer = digits + strings.Repeat("0", point-len(digits))
	default:
		integer, fraction = digits[:point], digits[point:]
	}
	integer = strings.TrimLeft(integer, "0")
	if integer == "" {
		integer = "0"
	}
	fraction = strings.TrimRight(fraction, "0")
	if sign == "-" && integer != "0" {
		integer = sign + integer
	}
	return integer, fraction, true
}

func decimalDigits(value string) bool {
	for _, r := range value {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func groupedDecimalInteger(value string) string {
	sign := ""
	if strings.HasPrefix(value, "-") {
		sign, value = "-", value[1:]
	}
	first := len(value) % 3
	if first == 0 {
		first = 3
	}
	var out strings.Builder
	out.WriteString(sign)
	out.WriteString(value[:first])
	for i := first; i < len(value); i += 3 {
		out.WriteByte(',')
		out.WriteString(value[i : i+3])
	}
	return out.String()
}

// upbitTimeText shows a time in KST, or 미확인 when AT sent none.
func upbitTimeText(at time.Time) string {
	if at.IsZero() {
		return "미확인"
	}
	return at.In(kst).Format("2006-01-02 15:04:05 KST")
}

func componentText(value json.Number) string {
	if n, ok := numberValue(value); ok {
		return strconv.FormatFloat(n, 'f', 1, 64)
	}
	return "—"
}

func numberValue(value json.Number) (float64, bool) {
	if value == "" {
		return 0, false
	}
	n, err := strconv.ParseFloat(value.String(), 64)
	return n, err == nil
}
