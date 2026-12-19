package board

import (
	"context"
	"encoding/json"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/auth"
	"github.com/mgh3326/factortrail/internal/providers/chartapi"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// quizShape is a synthetic series, open high low close an hour, with one of
// each thing the detectors find: a swing low at 90 and a swing high at 110, a
// sweep of the low to 87, a bullish order block (candle low 92, body 93–95.5)
// and fair value gaps 96–106 and 108–109 whose range low is the sweep's 87.
var quizShape = [][4]float64{
	{100, 102, 99, 101}, {101, 103, 98, 100}, {100, 101, 90, 99}, {99, 103, 97, 102}, {102, 104, 98, 103},
	{103, 110, 101, 104}, {104, 105, 99, 100}, {100, 104, 96, 101}, {95, 96, 87, 95.5}, {95.5, 96, 92, 93},
	{93, 108, 92.5, 107}, {107, 112, 106, 111}, {111, 115, 109, 114}, {114, 116, 112, 113}, {113, 114, 111, 112},
}

// quizShapeBars are the slots of quizShape ending at the cutoff, or of its
// mirror around 100, which holds the short side of everything.
func quizShapeBars(mirror bool) []jBar {
	text := func(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }
	out := make([]jBar, len(quizShape))
	for i, b := range quizShape {
		o, h, l, c := b[0], b[1], b[2], b[3]
		if mirror {
			o, h, l, c = 200-o, 200-l, 200-h, 200-c
		}
		at := quizCutoff.Add(-time.Duration(len(quizShape)-i) * time.Hour)
		out[i] = jBar{T: at.Unix(), S: "ok", O: text(o), H: text(h), L: text(l), C: text(c)}
	}
	return out
}

func quizLevelAt(t *testing.T, levels []quizLevel, price string) quizLevel {
	t.Helper()
	for _, l := range levels {
		if l.Price == price {
			return l
		}
	}
	t.Fatalf("no candidate at %s: %+v", price, levels)
	return quizLevel{}
}

// Desired 2 and 3: candidates come from the bars through the existing
// detectors, each named, and the rule stops are marked for their side.
func TestQuizLevelsFromBars(t *testing.T) {
	for _, side := range []struct {
		name   string
		mirror bool
		want   []quizLevel
	}{
		{"long", false, []quizLevel{
			{Price: "87", Name: "스윕 꼬리 끝 · FVG 구간 저점 · 스윙 저점", Long: true},
			{Price: "92", Name: "OB 아래 끝", Long: true},
			{Price: "95.5", Name: "OB 박스 상단"}, {Price: "93", Name: "OB 박스 하단"},
			{Price: "109", Name: "FVG 박스 상단"}, {Price: "108", Name: "FVG 박스 하단"},
			{Price: "106", Name: "FVG 박스 상단"}, {Price: "96", Name: "FVG 박스 하단"},
			{Price: "110", Name: "스윙 고점"}, {Price: "90", Name: "스윙 저점"},
		}},
		{"short", true, []quizLevel{
			{Price: "113", Name: "스윕 꼬리 끝 · FVG 구간 고점 · 스윙 고점", Short: true},
			{Price: "108", Name: "OB 위 끝", Short: true},
			{Price: "107", Name: "OB 박스 상단"}, {Price: "104.5", Name: "OB 박스 하단"},
			{Price: "92", Name: "FVG 박스 상단"}, {Price: "91", Name: "FVG 박스 하단"},
			{Price: "104", Name: "FVG 박스 상단"}, {Price: "94", Name: "FVG 박스 하단"},
			{Price: "90", Name: "스윙 저점"}, {Price: "110", Name: "스윙 고점"},
		}},
	} {
		levels := quizLevels("upbit", "1h", time.Hour, quizShapeBars(side.mirror))
		for _, want := range side.want {
			got := quizLevelAt(t, levels, want.Price)
			if got.At == "" {
				t.Errorf("candidate %s lacks a source bar", got.Price)
			}
			want.At = got.At
			if got != want {
				t.Errorf("%s: candidate %s = %+v, want %+v", side.name, want.Price, got, want)
			}
		}
		// Only the detectors' own stops carry the rule mark.
		var marked []string
		for _, l := range levels {
			if l.Long && !side.mirror || l.Short && side.mirror {
				marked = append(marked, l.Price)
			}
		}
		want := []string{"87", "92"}
		if side.mirror {
			want = []string{"113", "108"}
		}
		if !slices.Equal(marked, want) {
			t.Errorf("%s rule stops = %v, want %v", side.name, marked, want)
		}
	}
	// A bar that is not stored is no candidate and breaks no other read.
	bars := quizShapeBars(false)
	bars[8] = jBar{T: bars[8].T, S: "unknown"}
	for _, l := range quizLevels("upbit", "1h", time.Hour, bars) {
		if l.Price == "87" {
			t.Errorf("a candidate from a missing bar: %+v", l)
		}
	}
	if got := quizLevels("upbit", "1h", time.Hour, nil); got != nil {
		t.Errorf("no bars give %+v", got)
	}
}

// quizShapeSource serves quizShape as minute bars up to the cutoff, and a flat
// 120 bar for every hour after it.
func quizShapeSource() chartapi.Source { return quizHourSource{quizShapeBars(false)} }

type quizHourSource struct{ bars []jBar }

func (f quizHourSource) Bars(_ context.Context, q chartapi.Query) (chartapi.Response, error) {
	var out chartapi.Response
	for at := q.From; at.Before(q.To); at = at.Add(time.Minute) {
		bar := &chartapi.Bar{Open: "120", High: "121", Low: "119", Close: "120", Volume: "1"}
		status := chartapi.StatusConfirmed
		if at.Before(quizCutoff) {
			i := slices.IndexFunc(f.bars, func(b jBar) bool { return b.T == at.Truncate(time.Hour).Unix() })
			if i < 0 {
				bar, status = nil, chartapi.StatusNotCollected
			} else {
				b := f.bars[i]
				bar.Open, bar.High, bar.Low, bar.Close = b.O, b.H, b.L, b.C
			}
		}
		out.Bars = append(out.Bars, chartapi.BarStatus{Time: at, Status: status, Bar: bar})
	}
	return out, nil
}

var quizWhatIfRE = regexp.MustCompile(`(?s)<div class="quiz-whatif-data" hidden>(.*?)</div>`)

func quizPanels(t *testing.T, body string) []quizWhatIf {
	t.Helper()
	var out []quizWhatIf
	for _, match := range quizWhatIfRE.FindAllStringSubmatch(body, -1) {
		var w quizWhatIf
		if err := json.Unmarshal([]byte(html.UnescapeString(match[1])), &w); err != nil {
			t.Fatal(err)
		}
		out = append(out, w)
	}
	return out
}

// Desired 1 and 2: every plan item has a panel, in its answer form before the
// reveal and with the key after it, and only then with the evidence spots.
func TestQuizWhatIfPanelsOfThePage(t *testing.T) {
	body := quizPageBody(t, quizAllKinds(), quizShapeSource())
	panels := quizPanels(t, body)
	if len(panels) != 1 {
		t.Fatalf("panels = %+v", panels)
	}
	open := panels[0]
	if open.Item != 3 || !open.Draft || open.Symbol != "UPBIT:BTCKRW" || open.Base != "BTC" || open.Quote != "KRW" ||
		open.Entry != "112" || open.Last != "112" || open.Stop != "" || open.TP1 != "" || open.Decimals != 1 ||
		open.Low != "87" || open.High != "116" || open.From != quizCutoff.Add(-12*time.Hour).Unix() {
		t.Fatalf("panel before the reveal = %+v", open)
	}
	if got := quizLevelAt(t, open.Levels, "92"); !got.Long || got.Name != "" || got.At == "" {
		t.Errorf("candidate = %+v", got)
	}
	if slices.ContainsFunc(open.Levels, func(l quizLevel) bool { return l.Spot }) {
		t.Errorf("evidence before the reveal: %+v", open.Levels)
	}
	// The panel sits after the plan's form, not inside it, and can fill it.
	form := strings.Index(body, `data-kind="plan"`)
	end := form + strings.Index(body[form:], "</form>")
	panel := strings.Index(body, `class="quiz-whatif panel" data-item="3"`)
	if form < 0 || panel < end {
		t.Errorf("panel at %d, plan form ends %d", panel, end)
	}
	for _, want := range []string{"이 값으로 답하기", `value="10000"`, "계좌 금액 (KRW)", `data-price="entry"`, `data-price="stop"`,
		`data-price="tp1"`, `data-price="tp2"`, `type="range"`, "quiz-whatif.js"} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}

	// A saved answer is where the panel starts.
	d := quizAllKinds()
	d.Answers = []predictions.QuizAnswerRow{{ItemSeq: 3, Answer: json.RawMessage(`{"entry":"111.50","stop":"92","tp1":"130","tp2":"140","decision":"enter"}`)}}
	if got := quizPanels(t, quizPageBody(t, d, quizShapeSource()))[0]; got.Entry != "111.5" || got.Stop != "92" || got.TP1 != "130" || got.TP2 != "140" {
		t.Errorf("panel of a saved answer = %+v", got)
	}

	body = quizPageBody(t, revealed(quizAllKinds()), quizShapeSource())
	panels = quizPanels(t, body)
	if len(panels) != 1 {
		t.Fatalf("revealed panels = %+v", panels)
	}
	after := panels[0]
	if after.Draft || after.Entry != "100" || after.Stop != "95" || after.TP1 != "110" || after.TP2 != "120" {
		t.Errorf("revealed panel = %+v", after)
	}
	if got := quizLevelAt(t, after.Levels, "92"); got.Name != "OB 아래 끝" || got.At != quizLevelAt(t, open.Levels, "92").At {
		t.Errorf("revealed OB candidate = %+v", got)
	}
	for _, level := range open.Levels {
		if level.Name != "" || level.At == "" {
			t.Errorf("unrevealed level must carry only its bar time as a label: %+v", level)
		}
	}
	if open.LastAt != quizChipTime(quizCutoff.Add(-time.Hour)) {
		t.Errorf("latest close bar time = %q", open.LastAt)
	}
	// The item's own spots are candidates, under their card numbers, merged
	// into the detected price they share. Another item's are not.
	for price, name := range map[string]string{"100": "근거 3 secret 진입", "95": "근거 4 secret 손절", "110": "스윙 고점 · 근거 5 secret 목표"} {
		if got := quizLevelAt(t, after.Levels, price); got.Name != name || !got.Spot {
			t.Errorf("spot candidate %s = %+v, want %s", price, got, name)
		}
	}
	if slices.ContainsFunc(after.Levels, func(l quizLevel) bool { return l.Price == "92.222" || l.Price == "105" }) {
		t.Errorf("another item's spot: %+v", after.Levels)
	}
	// Detected candidates still come from the bars up to the cutoff alone.
	if slices.ContainsFunc(after.Levels, func(l quizLevel) bool { return l.Price == "121" || l.Price == "119" }) {
		t.Errorf("a candidate from after the cutoff: %+v", after.Levels)
	}
	if strings.Contains(body, "이 값으로 답하기") {
		t.Error("a revealed panel offers to answer")
	}
}

// A question with no chart keeps its panel; one with no plan item has none.
func TestQuizWhatIfWithoutBarsOrPlan(t *testing.T) {
	body := quizPageBody(t, quizAllKinds(), nil)
	if got := quizPanels(t, body); len(got) != 1 || len(got[0].Levels) != 0 || got[0].Last != "" || got[0].From != 0 {
		t.Errorf("panels without bars = %+v", got)
	}
	d := quizAllKinds()
	d.Items = d.Items[:2]
	if body := quizPageBody(t, d, quizShapeSource()); strings.Contains(body, "quiz-whatif") {
		t.Error("a question with no plan item has a panel")
	}
	for symbol, want := range map[string][3]string{
		"BINANCE:ETHUSDT": {"binance", "ETH", "USDT"}, "BINANCE:SOLFDUSD": {"binance", "SOL", "FDUSD"},
		"UPBIT:ETHBTC": {"upbit", "ETH", "BTC"},
	} {
		if market, base, quote, ok := quizPair(symbol); !ok || [3]string{market, base, quote} != want {
			t.Errorf("%s = %s %s %s %v", symbol, market, base, quote, ok)
		}
	}
}

// Desired 5: the 1% size is the chart's risk/reward calculation, in a sentence.
func TestQuizSize(t *testing.T) {
	store := &boardQuizFixture{}
	h, err := New(&fixture{}, WithQuiz(store))
	if err != nil {
		t.Fatal(err)
	}
	post := func(origin string, pairs ...string) (int, string) {
		form := url.Values{"symbol": {"UPBIT:BTCKRW"}, "side": {"long"}, "entry": {"100"}, "stop": {"95"}, "target": {"110"}, "account": {"10,000"}}
		for i := 0; i < len(pairs); i += 2 {
			form.Set(pairs[i], pairs[i+1])
		}
		r := httptest.NewRequest(http.MethodPost, "https://board.example/quiz/size", strings.NewReader(form.Encode()))
		r = r.WithContext(auth.WithIdentity(r.Context(), auth.Identity{Email: "operator@example.com"}))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", origin)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		var out struct{ Text string }
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out.Text
	}
	const own = "https://board.example"
	for _, c := range []struct {
		name  string
		pairs []string
		code  int
		want  string
	}{
		// 1% of 10,000 over a risk of 5 and the 0.15 round-trip cost.
		{"upbit", nil, 200, "계좌 10,000 KRW의 1%인 100 KRW까지만 잃으려면 수량은 최대 19.41747572 BTC, 포지션 금액은 1,942 KRW입니다(왕복 비용 포함)."},
		{"binance short", []string{"symbol", "BINANCE:ETHUSDT", "side", "short", "stop", "110", "target", "80"}, 200,
			"계좌 10,000 USDT의 1%인 100 USDT까지만 잃으려면 수량은 최대 9.75609756 ETH, 포지션 금액은 975.61 USDT입니다(왕복 비용 포함)."},
		{"too small", []string{"account", "0.000001", "entry", "100000000", "stop", "1", "target", "200000000"}, 200,
			"계좌 0 KRW의 1%인 0 KRW까지만 잃으려면 살 수 있는 최소 수량이 없습니다."},
		{"stop side", []string{"stop", "105"}, 400, "손절가는 매수 진입가 아래, 매도 진입가 위에 있어야 합니다."},
		{"no account", []string{"account", ""}, 400, "계좌 금액은 0보다 큰 소수로 입력하세요."},
		{"bad account", []string{"account", "-5"}, 400, "계좌 금액은 0보다 큰 소수로 입력하세요."},
		{"symbol", []string{"symbol", "KRX:005930"}, 400, "지원하는 시장을 고르세요."},
	} {
		if code, text := post(own, c.pairs...); code != c.code || text != c.want {
			t.Errorf("%s = %d %q, want %d %q", c.name, code, text, c.code, c.want)
		}
	}
	if code, _ := post("https://elsewhere.example"); code != http.StatusForbidden {
		t.Errorf("cross-origin size = %d", code)
	}
}

// The panel in the browser (candidate chips, rule marks, the warning, verdict
// bands, the chart box, the size and filling the answer) is tested by running
// the script itself.
func TestQuizWhatIfScript(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("node is needed to test assets/quiz-whatif.js")
		}
		t.Skip("node is not installed")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if out, err := exec.CommandContext(ctx, node, "--test", "quiz-whatif.test.cjs").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

func TestQuizSizingRiskLimits(t *testing.T) {
	h, err := New(&fixture{}, WithQuiz(&boardQuizFixture{}))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		risk, exposure, loss, warning string
		code                          int
	}{
		{"2", "38.834951%", "2%", "", 200},
		{"2.5", "48.543689%", "2.5%", "근거가 여러 개 겹칠 때만", 200},
		{"5", "97.087379%", "5%", "근거가 여러 개 겹칠 때만", 200},
		{"5.000000000000000001", "", "", "", 400},
	} {
		form := url.Values{"symbol": {"UPBIT:BTCKRW"}, "side": {"long"}, "entry": {"100"},
			"stop": {"95"}, "target": {"110"}, "account": {"10000"}, "risk": {tc.risk}}
		r := httptest.NewRequest(http.MethodPost, "https://board.example/quiz/size", strings.NewReader(form.Encode()))
		r = r.WithContext(auth.WithIdentity(r.Context(), auth.Identity{Email: "operator@example.com"}))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", "https://board.example")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		var out struct {
			Text, ExposurePercent, LossPercent, RiskWarning string
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != tc.code ||
			out.ExposurePercent != tc.exposure || out.LossPercent != tc.loss || out.RiskWarning != tc.warning {
			t.Fatalf("risk %s = %d %s (%v)", tc.risk, w.Code, w.Body, err)
		}
		if tc.code == 400 && out.Text != "위험 비율은 5%를 초과할 수 없습니다." {
			t.Fatalf("refusal = %q", out.Text)
		}
	}
}

func TestQuizSizingPresetsOnPage(t *testing.T) {
	body := quizPageBody(t, quizAllKinds(), quizShapeSource())
	requireText(t, body, `data-risk list="board-risk-presets"`,
		`<datalist id="board-risk-presets"><option value="1"><option value="2"><option value="3"></datalist>`,
		`class="quiz-size-percentages" hidden`, `class="quiz-size-warning" hidden`)
	if strings.Count(body, `id="board-risk-presets"`) != 1 {
		t.Fatal("quiz needs exactly one preset list")
	}
}
