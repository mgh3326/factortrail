package predictions

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

// Synthetic data only (hk 9308): made-up prices on the quiz's own bar grid.

// identifyWithTolerance is an identify item whose key carries tolerance_pct as
// written: a JSON number, a JSON string, or absent when raw is empty.
func identifyWithTolerance(raw string) QuizItem {
	key := `{"concept":"order_block","anchors":[{"bar_open_at":"2026-03-01T10:00:00Z","price":"200"}]`
	if raw != "" {
		key += `,"tolerance_pct":` + raw
	}
	return quizItem("order_block", QuizIdentify, key+`}`)
}

// TestIdentifyToleranceNumberOrString is the identify tolerance_pct rule: a
// number or a decimal string from above 0 to 5, one definition for the
// validator, the tool description and the grading. Stored keys keep the
// canonical decimal string the grading reads.
func TestIdentifyToleranceNumberOrString(t *testing.T) {
	good := map[string]string{
		`0.5`:     "0.5",
		`5`:       "5",
		`0.01`:    "0.01",
		`"2"`:     "2",
		`""`:      DefaultTolerancePct,
		`2.25`:    "2.25",
		``:        DefaultTolerancePct,
		`null`:    DefaultTolerancePct,
		`"0.125"`: "0.125",
	}
	for raw, want := range good {
		q := testQuiz(identifyWithTolerance(raw))
		out, err := q.Normalized()
		if err != nil {
			t.Errorf("tolerance_pct %q refused: %v", raw, err)
			continue
		}
		var k identifyKey
		if err := json.Unmarshal(out.Items[0].AnswerKey, &k); err != nil {
			t.Fatal(err)
		}
		if k.TolerancePct != want {
			t.Errorf("tolerance_pct %q stored as %q, want %q", raw, k.TolerancePct, want)
		}
	}

	bad := []string{`0`, `"0"`, `-1`, `5.01`, `"6"`, `"1e-1"`, `true`, `[1]`, `"abc"`, `0.5.1`}
	for _, raw := range bad {
		q := testQuiz(identifyWithTolerance(raw))
		if _, err := q.Normalized(); !errors.Is(err, ErrInvalid) {
			t.Errorf("tolerance_pct %q accepted: %v", raw, err)
		}
	}
}

// levelWithTolerance is a level item whose key carries tolerance_pct as
// written: a JSON number, a JSON string, or absent when raw is empty.
func levelWithTolerance(raw string) QuizItem {
	key := `{"field":"stop","price":"1000"`
	if raw != "" {
		key += `,"tolerance_pct":` + raw
	}
	return quizItem("support_resistance", QuizLevel, key+`}`)
}

// TestLevelToleranceNumberOrString is the level tolerance_pct rule: the same
// number or decimal string from above 0 to 5 as identify and number, with the
// default filled in and the canonical decimal string stored. The decimal
// string "0" the previous save path stored stays accepted as exact match.
func TestLevelToleranceNumberOrString(t *testing.T) {
	good := map[string]string{
		`0.5`:     "0.5",
		`5`:       "5",
		`0.01`:    "0.01",
		`"2"`:     "2",
		`2.25`:    "2.25",
		``:        DefaultTolerancePct,
		`null`:    DefaultTolerancePct,
		`"0.125"`: "0.125",
		`"0"`:     "0",
		`"0.0"`:   "0.0",
	}
	for raw, want := range good {
		out, err := testQuiz(levelWithTolerance(raw)).Normalized()
		if err != nil {
			t.Errorf("tolerance_pct %q refused: %v", raw, err)
			continue
		}
		var k levelKey
		if err := json.Unmarshal(out.Items[0].AnswerKey, &k); err != nil {
			t.Fatal(err)
		}
		if k.TolerancePct != want {
			t.Errorf("tolerance_pct %q stored as %q, want %q", raw, k.TolerancePct, want)
		}
	}

	bad := []string{`0`, `-1`, `5.01`, `"6"`, `"1e-1"`, `true`, `[1]`, `"abc"`, `0.5.1`, `101`}
	for _, raw := range bad {
		if _, err := testQuiz(levelWithTolerance(raw)).Normalized(); !errors.Is(err, ErrInvalid) {
			t.Errorf("tolerance_pct %q accepted: %v", raw, err)
		}
	}
}

// TestLevelToleranceGrades: a level key grades within its tolerance_pct,
// numeric, the legacy decimal string "0", or the default 0.5 percent when
// absent.
func TestLevelToleranceGrades(t *testing.T) {
	answer := func(price string) json.RawMessage {
		return json.RawMessage(`{"field":"stop","price":"` + price + `"}`)
	}
	for _, c := range []struct{ name, raw, price, want string }{
		{"numeric inside", `2`, "1019.99", ResultCorrect},
		{"numeric outside", `2`, "1020.01", ResultIncorrect},
		{"default inside", ``, "1004.99", ResultCorrect},
		{"default outside", ``, "1005.01", ResultIncorrect},
		{"legacy zero exact", `"0"`, "1000.0", ResultCorrect},
		{"legacy zero outside", `"0"`, "1000.01", ResultIncorrect},
	} {
		out, err := testQuiz(levelWithTolerance(c.raw)).Normalized()
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got, _, _ := GradeQuizAnswer(QuizLevel, "1h", QuizResolved, out.Items[0].AnswerKey, answer(c.price)); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}

// TestIdentifyToleranceSurvivesTheGrade: a stored identify key with a numeric
// tolerance grades within it, the same as one written with a string.
func TestIdentifyToleranceSurvivesTheGrade(t *testing.T) {
	out, err := testQuiz(identifyWithTolerance(`0.5`)).Normalized()
	if err != nil {
		t.Fatal(err)
	}
	key := out.Items[0].AnswerKey
	answer := func(price string) json.RawMessage {
		return json.RawMessage(`{"concept":"order_block","anchors":[{"bar_open_at":"2026-03-01T10:00:00Z","price":"` + price + `"}]}`)
	}
	inside, outside := answer("200.9"), answer("201.5")
	if got, _, _ := GradeQuizAnswer(QuizIdentify, "1h", QuizResolved, key, inside); got != ResultCorrect {
		t.Errorf("within 0.5%%: %s", got)
	}
	if got, _, _ := GradeQuizAnswer(QuizIdentify, "1h", QuizResolved, key, outside); got != ResultPartial {
		t.Errorf("outside 0.5%%: %s", got)
	}
}

// liveFirstHitItem is an outcome_guess item of a live question as the writer
// saves it (rows shaped like hk 9308's ids 19 and 27): the key holds no
// direction, and the item declares the entry, stop and target.
func liveFirstHitItem(firstHit string) QuizItem {
	item := quizItem("channel", QuizOutcomeGuess, `{}`)
	item.FirstHit = json.RawMessage(firstHit)
	return item
}

const longFirstHit = `{"entry":"100","stop":"98","target":"106"}`

// TestFirstHitDeclaration: the declaration lives on the item, is ordered as a
// long or a short, and cannot repeat in the key.
func TestFirstHitDeclaration(t *testing.T) {
	q := testQuiz(liveFirstHitItem(longFirstHit))
	q.Mode = QuizLive
	out, err := q.Normalized()
	if err != nil {
		t.Fatalf("live item with a declared first_hit refused: %v", err)
	}
	if got := string(out.Items[0].FirstHit); got != `{"entry":"100","stop":"98","target":"106"}` {
		t.Errorf("first_hit stored as %s", got)
	}
	// The declaration is stored in the item's evidence and read back from it.
	if got := string(storedFirstHit(out.Items[0].Evidence)); got != `{"entry":"100","stop":"98","target":"106"}` {
		t.Errorf("stored evidence reads first_hit as %s", got)
	}
	if storedFirstHit(json.RawMessage(quizEvidenceJSON)) != nil {
		t.Error("an item without a declaration reads one")
	}
	// A caller cannot write the declaration into evidence directly.
	smuggled := quizItem("channel", QuizOutcomeGuess, `{}`)
	smuggled.Evidence = json.RawMessage(`{"anchors":[{"bar_open_at":"2026-03-01T00:00:00Z"}],"first_hit":{"entry":"100","stop":"98","target":"106"}}`)
	liveSmuggled := testQuiz(smuggled)
	liveSmuggled.Mode = QuizLive
	if _, err := liveSmuggled.Normalized(); !errors.Is(err, ErrInvalid) {
		t.Errorf("evidence carrying first_hit accepted: %v", err)
	}

	short := liveFirstHitItem(`{"entry":"100","stop":"102","target":"94"}`)
	shortQ := testQuiz(short)
	shortQ.Mode = QuizLive
	if _, err := shortQ.Normalized(); err != nil {
		t.Errorf("short declaration refused: %v", err)
	}

	bad := map[string]QuizItem{
		"not ordered":     liveFirstHitItem(`{"entry":"100","stop":"98","target":"90"}`),
		"target on entry": liveFirstHitItem(`{"entry":"100","stop":"98","target":"100"}`),
		"missing target":  liveFirstHitItem(`{"entry":"100","stop":"98"}`),
		"unknown field":   liveFirstHitItem(`{"entry":"100","stop":"98","target":"106","tp1":"1"}`),
		"not decimal":     liveFirstHitItem(`{"entry":"100","stop":"98","target":"1e2"}`),
		"zero stop":       liveFirstHitItem(`{"entry":"100","stop":"0","target":"106"}`),
		"not an object":   liveFirstHitItem(`"stop"`),
		"on a level item": levelWithFirstHit(),
	}
	for name, item := range bad {
		q := testQuiz(item)
		q.Mode = QuizLive
		if _, err := q.Normalized(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s accepted: %v", name, err)
		}
	}

	both := liveFirstHitItem(longFirstHit)
	both.AnswerKey = json.RawMessage(`{"direction":"up","first_hit":"stop"}`)
	q = testQuiz(both)
	if _, err := q.Normalized(); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "first_hit") {
		t.Errorf("key and declaration both holding first_hit accepted: %v", err)
	}

	null := quizItem("channel", QuizOutcomeGuess, `{"direction":"up"}`)
	null.FirstHit = json.RawMessage(`null`)
	if out, err := testQuiz(null).Normalized(); err != nil || out.Items[0].FirstHit != nil {
		t.Errorf("null declaration: %v, %s", err, out.Items[0].FirstHit)
	}
}

// TestLiveOutcomeKeyValidatesFirstHit: a live question's key may leave the
// direction out, but a first_hit that is given is still one of quizFirstHits.
func TestLiveOutcomeKeyValidatesFirstHit(t *testing.T) {
	q := testQuiz(quizItem("channel", QuizOutcomeGuess, `{"first_hit":"bananas"}`))
	q.Mode = QuizLive
	if _, err := q.Normalized(); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "first_hit must be target, stop or none") {
		t.Errorf("live key with first_hit bananas: err = %v, want invalid naming first_hit", err)
	}
	for _, tc := range []struct{ key, want string }{
		{`{"first_hit":"target"}`, `{"first_hit":"target"}`},
		{`{}`, `{}`},
		{`{"first_hit":""}`, `{}`},
	} {
		q := testQuiz(quizItem("channel", QuizOutcomeGuess, tc.key))
		q.Mode = QuizLive
		out, err := q.Normalized()
		if err != nil || string(out.Items[0].AnswerKey) != tc.want {
			t.Errorf("live key %s = %s, %v, want %s", tc.key, out.Items[0].AnswerKey, err, tc.want)
		}
	}
}

// TestFirstHitAskedFromTheItem: the answer form asks for first_hit when the
// item declares it, even when the key holds no first_hit yet.
func TestFirstHitAskedFromTheItem(t *testing.T) {
	row := QuizItemRow{Seq: 1, Kind: QuizOutcomeGuess, AnswerKey: json.RawMessage(`{}`), FirstHit: json.RawMessage(longFirstHit)}
	if got := quizAsk(row).Fields; !slices.Equal(got, []string{"direction", "first_hit"}) {
		t.Errorf("ask fields = %v", got)
	}
	row.FirstHit = nil
	if got := quizAsk(row).Fields; !slices.Equal(got, []string{"direction"}) {
		t.Errorf("undeclared ask fields = %v", got)
	}
}

// TestFirstHitOf is the first touch rule: entry fills first; then the stop or
// the target, whichever the bars reach first; a bar that reaches both is the
// stop; a level never reached, or an entry never filled, is none.
func TestFirstHitOf(t *testing.T) {
	long := mustDecl(t, longFirstHit)
	short := mustDecl(t, `{"entry":"100","stop":"102","target":"94"}`)
	bar := func(low, high string) QuizBar { return QuizBar{Low: low, High: high} }
	cases := []struct {
		name string
		d    firstHitDecl
		bars []QuizBar
		want string
	}{
		{"never filled", long, []QuizBar{bar("101", "105"), bar("104", "120")}, firstHitNone},
		{"filled, neither level", long, []QuizBar{bar("99", "103"), bar("100", "105")}, firstHitNone},
		{"stop first", long, []QuizBar{bar("99", "103"), bar("97", "104"), bar("100", "107")}, firstHitStop},
		{"target first", long, []QuizBar{bar("99", "103"), bar("101", "106"), bar("97", "104")}, firstHitTarget},
		{"same bar is stop", long, []QuizBar{bar("97", "107")}, firstHitStop},
		{"fill target then stop", long, []QuizBar{bar("99", "106"), bar("97", "101")}, firstHitStop},
		{"fill target then target", long, []QuizBar{bar("99", "106"), bar("101", "106")}, firstHitTarget},
		{"fill bar reaches stop", long, []QuizBar{bar("98", "101")}, firstHitStop},
		{"later both is stop", long, []QuizBar{bar("99", "101"), bar("97", "107")}, firstHitStop},
		{"touch on the level", long, []QuizBar{bar("100", "100"), bar("98", "98")}, firstHitStop},
		{"short: stop first", short, []QuizBar{bar("99", "101"), bar("98", "102")}, firstHitStop},
		{"short fill target then stop", short, []QuizBar{bar("94", "101"), bar("101", "103")}, firstHitStop},
		{"short fill target then target", short, []QuizBar{bar("94", "101"), bar("94", "99")}, firstHitTarget},
		{"short fill stop", short, []QuizBar{bar("100", "102")}, firstHitStop},
		{"short later both is stop", short, []QuizBar{bar("99", "101"), bar("93", "103")}, firstHitStop},
		{"short: never filled", short, []QuizBar{bar("101", "110")}, firstHitNone},
		{"no bars", long, nil, firstHitNone},
	}
	for _, c := range cases {
		if got := firstHitOf(c.d, c.bars); got != c.want {
			t.Errorf("%s: got %s, want %s", c.name, got, c.want)
		}
	}
}

// levelWithFirstHit is a level item wrongly declaring a first_hit part.
func levelWithFirstHit() QuizItem {
	item := quizItem("fvg", QuizLevel, `{"field":"stop","price":"98"}`)
	item.FirstHit = json.RawMessage(longFirstHit)
	return item
}

func mustDecl(t *testing.T, raw string) firstHitDecl {
	t.Helper()
	var d firstHitDecl
	if err := json.Unmarshal([]byte(raw), &d); err != nil {
		t.Fatal(err)
	}
	return d
}

// TestFirstHitGradeAfterTheBars: the grade of an answer whose item declares a
// first_hit part is the direction against the key and the first_hit against the
// bars; missing bars leave the grade ungraded, not wrong.
func TestFirstHitGradeAfterTheBars(t *testing.T) {
	key := json.RawMessage(`{"direction":"up"}`)
	answer := json.RawMessage(`{"direction":"up","first_hit":"target"}`)
	cases := []struct {
		name string
		hit  QuizFirstHitResult
		want string
	}{
		{"both", QuizFirstHitResult{Hit: firstHitTarget}, ResultCorrect},
		{"direction only", QuizFirstHitResult{Hit: firstHitStop}, ResultPartial},
		{"missing bars", QuizFirstHitResult{Reason: "no bars"}, ResultUngraded},
	}
	for _, c := range cases {
		if got, _ := gradeDeclaredOutcome(key, answer, c.hit); got != c.want {
			t.Errorf("%s: got %s, want %s", c.name, got, c.want)
		}
	}
	wrongDirection := json.RawMessage(`{"direction":"down","first_hit":"none"}`)
	if got, _ := gradeDeclaredOutcome(key, wrongDirection, QuizFirstHitResult{Hit: firstHitNone}); got != ResultPartial {
		t.Errorf("none hit named, direction wrong: %s", got)
	}
}

// TestWindowBarsStayOnTheGrid: the window reads whole bars on the timeframe's
// grid from the first one at or after cutoff_at, and reports a missing bar.
func TestWindowBarsStayOnTheGrid(t *testing.T) {
	q := QuizQuestionRow{Symbol: "UPBIT:BTCKRW", TF: "1h",
		CutoffAt: quizCutoff.Add(30 * time.Minute), OutcomeUntil: quizCutoff.Add(3 * time.Hour)}
	var opens []time.Time
	lookup := func(_ context.Context, symbol, tf string, from, until time.Time) ([]QuizBar, error) {
		if symbol != q.Symbol || tf != q.TF {
			t.Errorf("lookup for %s %s", symbol, tf)
		}
		opens = append(opens, from, until)
		return []QuizBar{{Low: "1", High: "2"}, {Low: "1", High: "2"}}, nil
	}
	bars, reason, err := windowBars(context.Background(), lookup, q)
	if err != nil || reason != "" {
		t.Fatalf("window: %v %q", err, reason)
	}
	want := []time.Time{quizCutoff.Add(time.Hour), quizCutoff.Add(2 * time.Hour)}
	if len(bars) != 2 || len(opens) != 2 || !opens[0].Equal(want[0]) || !opens[1].Equal(want[1].Add(time.Hour)) {
		t.Errorf("range = %v, want from %v until %v", opens, want[0], want[1].Add(time.Hour))
	}

	gap := func(_ context.Context, _, _ string, _, _ time.Time) ([]QuizBar, error) {
		return []QuizBar{{Low: "1", High: "2"}, {}}, nil
	}
	if _, reason, _ := windowBars(context.Background(), gap, q); reason == "" {
		t.Error("a missing bar left the window decided")
	}

	boom := func(context.Context, string, string, time.Time, time.Time) ([]QuizBar, error) {
		return nil, errors.New("store down")
	}
	if _, _, err := windowBars(context.Background(), boom, q); err == nil {
		t.Error("a bar read error was swallowed")
	}
}

func TestWindowBarsChecksLimitBeforeOneRangeRead(t *testing.T) {
	for _, tc := range []struct {
		name   string
		count  int
		calls  int
		reason bool
	}{{"at limit", 2000, 1, false}, {"above limit", 2001, 0, true}} {
		t.Run(tc.name, func(t *testing.T) {
			q := QuizQuestionRow{Symbol: "UPBIT:BTCKRW", TF: "1h", CutoffAt: quizCutoff, OutcomeUntil: quizCutoff.Add(time.Duration(tc.count) * time.Hour)}
			calls := 0
			lookup := func(_ context.Context, _, _ string, from, until time.Time) ([]QuizBar, error) {
				calls++
				if !from.Equal(quizCutoff) || !until.Equal(q.OutcomeUntil) {
					t.Errorf("range [%s,%s), want [%s,%s)", from, until, quizCutoff, q.OutcomeUntil)
				}
				bars := make([]QuizBar, tc.count)
				for i := range bars {
					bars[i] = QuizBar{Low: "1", High: "2"}
				}
				return bars, nil
			}
			_, reason, err := windowBars(context.Background(), lookup, q)
			if err != nil || (reason != "") != tc.reason || calls != tc.calls {
				t.Errorf("window = reason %q, err %v, calls %d", reason, err, calls)
			}
		})
	}
}

func TestWindowBarsSkipsNoTradeButMissingIsUndetermined(t *testing.T) {
	q := QuizQuestionRow{Symbol: "UPBIT:BTCKRW", TF: "1h", CutoffAt: quizCutoff, OutcomeUntil: quizCutoff.Add(2 * time.Hour)}
	noTrade := func(context.Context, string, string, time.Time, time.Time) ([]QuizBar, error) {
		return []QuizBar{{NoTrade: true}, {Low: "99", High: "106"}}, nil
	}
	bars, reason, err := windowBars(context.Background(), noTrade, q)
	hit := firstHitOf(mustDecl(t, longFirstHit), bars)
	grade, _ := gradeDeclaredOutcome(json.RawMessage(`{"direction":"up"}`), json.RawMessage(`{"direction":"up","first_hit":"none"}`), QuizFirstHitResult{Hit: hit})
	if err != nil || reason != "" || hit != firstHitNone || grade == ResultUngraded {
		t.Errorf("no-trade slot: bars=%+v reason=%q err=%v", bars, reason, err)
	}
	missing := func(context.Context, string, string, time.Time, time.Time) ([]QuizBar, error) {
		return []QuizBar{{NoTrade: true}, {}}, nil
	}
	if _, reason, err := windowBars(context.Background(), missing, q); err != nil || reason == "" {
		t.Errorf("missing slot: reason=%q err=%v", reason, err)
	}
}
