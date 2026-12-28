package predictions

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mgh3326/factortrail/internal/markettime"
)

// The chart quiz (hk 9182) lives in the same factortrail schema, on the same
// write pool and migrations as the predictions: a question with its items, the
// answers, at most one reveal and the grades, all append-only.

// Quiz vocabularies. The same values are CHECK constraints in the schema.
const (
	QuizResolved = "resolved"
	QuizLive     = "live"

	QuizIdentify     = "identify"
	QuizLevel        = "level"
	QuizYesNo        = "yes_no"
	QuizChoice       = "choice"
	QuizPlan         = "plan"
	QuizFree         = "free"
	QuizOutcomeGuess = "outcome_guess"
	QuizNumber       = "number"

	AnsweredByOperator          = "operator"
	AnsweredByClaudeForOperator = "claude_for_operator"

	GraderAuto     = "auto"
	GraderClaude   = "claude"
	GraderOperator = "operator"

	ResultCorrect   = "correct"
	ResultPartial   = "partial"
	ResultIncorrect = "incorrect"
	ResultUngraded  = "ungraded"

	// A question's status: no answer yet, answered and not revealed, revealed.
	QuizOpen     = "open"
	QuizAnswered = "answered"
	QuizRevealed = "revealed"
)

// QuizTimeframes maps each quiz timeframe to its bar length.
var QuizTimeframes = markettime.Steps("15m", "1h", "4h", "12h", "1d")

// QuizSource is the timeframe a quiz bar of tf is read in, and its length. No
// reader serves 12h bars, so a 12h bar is made of its three 4h bars.
func QuizSource(tf string) (string, time.Duration) {
	if tf == "12h" {
		tf = "4h"
	}
	return tf, QuizTimeframes[tf]
}

var (
	// QuizKinds are the item kinds.
	QuizKinds = []string{QuizIdentify, QuizLevel, QuizYesNo, QuizChoice, QuizPlan, QuizFree, QuizOutcomeGuess, QuizNumber}
	// QuizLevelFields are the prices a level item may ask for.
	QuizLevelFields = []string{"entry", "stop", "target", "invalidation", "box_top", "box_bottom", "neckline", "tp1", "tp2"}
	// QuizNumberFields are the quantities a number item may ask for.
	QuizNumberFields = []string{"quantity", "notional", "exposure_pct", "loss_pct", "avg_price", "planned_loss", "r"}

	quizDirections = []string{"up", "down", "range"}
	quizFirstHits  = []string{"target", "stop", "none"}
	quizDecisions  = []string{"enter", "wait", "pass"}
	quizPlanPrices = []string{"entry", "stop", "tp1", "tp2"}

	// QuizAnchorKinds say what an evidence anchor marks on the chart. They
	// live in the item's evidence JSON, so the schema has no CHECK for them.
	QuizAnchorKinds = []string{"bar", "wick", "level", "zone", "entry", "stop", "target"}
)

// Limits, so one question stays small.
const (
	MaxQuizItems      = 20
	MaxQuizAnchors    = 20
	MaxQuizOptions    = 10
	MaxQuizOption     = 200
	MaxQuizText       = 4000 // prompt, explanation, rationale, free text, grade reason
	MaxRoundKey       = 64
	MaxQuizTags       = 20
	MaxQuizLectureTag = 100000
	MaxQuizLabel      = 60  // evidence anchor label, in characters
	MaxQuizItemLine   = 300 // an item's question or one hint, in characters
	MaxQuizHints      = 3
	MaxQuizUnit       = 20 // number key unit, in characters

	// DefaultTolerancePct is the price tolerance of a key that names none.
	DefaultTolerancePct = "0.5"
)

var (
	// ErrQuizNotFound answers a question, item or answer that is not stored.
	ErrQuizNotFound = errors.New("quiz record not found")

	conceptRE = regexp.MustCompile(`^[a-z][a-z0-9_]{1,40}$`)

	// quizAuthorRE is the writer's own service name, for example dots, muse or
	// writer-a. Migration 0027's CHECK on quiz_questions.author says the same.
	quizAuthorRE = regexp.MustCompile(`^[a-z][a-z0-9_-]{1,30}$`)
)

// quizPlaceholderAuthors are the words a prompt template leaves behind when the
// writer's name was never filled in (hk 9299). They are refused in any case.
var quizPlaceholderAuthors = []string{"author", "writer", "name", "unknown"}

// ValidQuizAuthor accepts a quiz author only when it is the writer's own
// lowercase service name. It refuses the placeholders a template can leave.
func ValidQuizAuthor(author string) error {
	for _, p := range quizPlaceholderAuthors {
		if strings.EqualFold(author, p) {
			return invalid("author %q is a placeholder: use the writer's own service name in lowercase, for example dots, duet, muse, pickle or gemini", author)
		}
	}
	if !quizAuthorRE.MatchString(author) {
		return invalid("author must be the writer's own service name: lowercase letters, digits, _ or -, 2 to 31 characters, starting with a letter")
	}
	return nil
}

// QuizAnchor is a point on the chart: a bar open time and, where it matters, a
// price as an exact decimal string.
type QuizAnchor struct {
	BarOpenAt time.Time `json:"bar_open_at"`
	Price     string    `json:"price,omitempty"`
}

// QuizEvidenceAnchor is an anchor of an item's evidence, which can also say
// what its spot is. Keys, answers and grading use QuizAnchor alone.
type QuizEvidenceAnchor struct {
	QuizAnchor
	// PriceHigh, when set, makes a zone from Price up to PriceHigh.
	PriceHigh string `json:"price_high,omitempty"`
	Kind      string `json:"kind,omitempty"`
	Label     string `json:"label,omitempty"`
}

// The keys and answers, one shape per kind. An answer has the fields of its key
// without the grading parameters.
type (
	identifyKey struct {
		Concept      string       `json:"concept"`
		Anchors      []QuizAnchor `json:"anchors"`
		TolerancePct string       `json:"tolerance_pct"`
	}
	// identifyKeyIn is an identify key as written: tolerance_pct is a JSON
	// number or a decimal string, read by identifyTolerance.
	identifyKeyIn struct {
		Concept      string          `json:"concept"`
		Anchors      []QuizAnchor    `json:"anchors"`
		TolerancePct json.RawMessage `json:"tolerance_pct"`
	}
	identifyAnswer struct {
		Concept string       `json:"concept"`
		Anchors []QuizAnchor `json:"anchors"`
	}
	// identifyAnswerIn is an identify answer as written. The evidence-only
	// anchor fields are read, whatever they hold, and dropped.
	identifyAnswerIn struct {
		Concept string `json:"concept"`
		Anchors []struct {
			QuizAnchor
			PriceHigh json.RawMessage `json:"price_high"`
			Kind      json.RawMessage `json:"kind"`
			Label     json.RawMessage `json:"label"`
		} `json:"anchors"`
	}
	levelKey struct {
		Field        string `json:"field"`
		Price        string `json:"price"`
		TolerancePct string `json:"tolerance_pct"`
	}
	// levelKeyIn is a level key as written: tolerance_pct is a JSON number
	// or a decimal string, read by levelTolerance.
	levelKeyIn struct {
		Field        string          `json:"field"`
		Price        string          `json:"price"`
		TolerancePct json.RawMessage `json:"tolerance_pct"`
	}
	levelAnswer struct {
		Field string `json:"field"`
		Price string `json:"price"`
	}
	// numberKeyIn is a number key as written: tolerance_pct is a JSON number
	// or a decimal string, read by identifyTolerance.
	numberKeyIn struct {
		Field        string          `json:"field"`
		Value        string          `json:"value"`
		TolerancePct json.RawMessage `json:"tolerance_pct"`
		Unit         string          `json:"unit,omitempty"`
	}
	numberKey struct {
		Field        string `json:"field"`
		Value        string `json:"value"`
		TolerancePct string `json:"tolerance_pct"`
		Unit         string `json:"unit,omitempty"`
	}
	numberAnswer struct {
		Field string `json:"field"`
		Value string `json:"value"`
	}
	yesNoValue struct {
		Value *bool `json:"value"`
	}
	choiceKey struct {
		Options []string `json:"options"`
		Correct []int    `json:"correct"`
	}
	choiceAnswer struct {
		Correct []int `json:"correct"`
	}
	planValue struct {
		Entry    string `json:"entry"`
		Stop     string `json:"stop"`
		TP1      string `json:"tp1"`
		TP2      string `json:"tp2,omitempty"`
		R        string `json:"r,omitempty"`
		Decision string `json:"decision"`
	}
	planKey struct {
		planValue
		// TolerancePct is per price: entry, stop, tp1 and tp2.
		TolerancePct map[string]string `json:"tolerance_pct"`
	}
	freeValue struct {
		Text string `json:"text,omitempty"`
	}
	outcomeValue struct {
		Direction string `json:"direction,omitempty"`
		FirstHit  string `json:"first_hit,omitempty"`
	}
	quizEvidence struct {
		Anchors []QuizEvidenceAnchor `json:"anchors"`
		// FirstHit is an outcome_guess item's declared first_hit part, stored with
		// the item's evidence; a caller never writes it in the evidence it sends.
		FirstHit json.RawMessage `json:"first_hit,omitempty"`
	}
)

// price returns the plan price of one of quizPlanPrices.
func (p planValue) price(name string) string {
	switch name {
	case "entry":
		return p.Entry
	case "stop":
		return p.Stop
	case "tp1":
		return p.TP1
	case "tp2":
		return p.TP2
	}
	return ""
}

// QuizFocus is the public chart window [From, Until) and its reference prices.
type QuizFocus struct {
	From            time.Time `json:"from"`
	Until           time.Time `json:"until"`
	ReferencePrices []string  `json:"reference_prices,omitempty"`
}

const (
	MaxQuizFocusPrices = 8
	MaxQuizHistoryBars = 1500
)

// IsQuizStock distinguishes session-based questions from continuous markets.
// The quiz writer validates the ticker with the chart_bars_until parser.
func IsQuizStock(symbol string) bool {
	exchange, _, _ := strings.Cut(symbol, ":")
	switch exchange {
	case "KRX", "NASDAQ", "NYSE", "AMEX":
		return true
	}
	return false
}

func (q QuizQuestion) normalizedFocus(f *QuizFocus) (*QuizFocus, error) {
	if f == nil {
		return nil, nil
	}
	step := QuizTimeframes[q.TF]
	end := q.CutoffAt
	if !IsQuizStock(q.Symbol) {
		end = end.Truncate(step)
	}
	if f.From.IsZero() || !f.From.Before(f.Until) || f.Until.After(end) {
		return nil, invalid("focus needs from < until within the bars closed by cutoff_at")
	}
	if f.From.Before(end.Add(-MaxQuizHistoryBars * step)) {
		return nil, invalid("focus must start within %d bars of cutoff_at", MaxQuizHistoryBars)
	}
	if len(f.ReferencePrices) > MaxQuizFocusPrices {
		return nil, invalid("focus takes at most %d reference_prices", MaxQuizFocusPrices)
	}
	for _, price := range f.ReferencePrices {
		if _, ok := positiveDecimal(price); !ok {
			return nil, invalid("focus reference_prices must be positive decimal strings")
		}
	}
	return &QuizFocus{From: f.From.UTC(), Until: f.Until.UTC(), ReferencePrices: slices.Clone(f.ReferencePrices)}, nil
}

// QuizItem is one concept asked about. Its seq is its position in the question,
// from 1.
type QuizItem struct {
	Focus       *QuizFocus
	Concept     string
	LectureTags []int32
	Kind        string
	AnswerKey   json.RawMessage
	Evidence    json.RawMessage
	Explanation string
	// FirstHit declares, on an outcome_guess item, the entry, stop and target
	// whose first touch the answer's first_hit names. Empty for none.
	FirstHit json.RawMessage
	// Question is the item's own question sentence and Hints up to MaxQuizHints
	// hints; both are shown before the reveal. Nil stores none.
	Question *string
	Hints    []string
}

const (
	QuizDrillShape = "shape"
	QuizDrillStop  = "stop"
	QuizDrillTP1   = "tp1"
)

// QuizQuestion is what a caller saves. There is no created_at: the database
// stamps it.
type QuizQuestion struct {
	Author       string
	Symbol       string
	TF           string
	CutoffAt     time.Time
	OutcomeUntil time.Time
	AnswerUntil  *time.Time
	Mode         string
	Prompt       string
	SourceRef    string
	RoundKey     string
	RequestID    *int64
	Replaces     *int64
	DrillStep    string
	Items        []QuizItem
}

// Normalized validates q and returns it with canonical keys and evidence, the
// default tolerances filled in. The rules that compare with created_at
// (cutoff_at not in the future, a resolved window already over) are the
// database's alone.
func (q QuizQuestion) Normalized() (QuizQuestion, error) {
	if err := ValidQuizAuthor(q.Author); err != nil {
		return q, err
	}
	if q.Replaces != nil && *q.Replaces < 1 {
		return q, invalid("replaces must be a positive question id")
	}
	if !symbolRE.MatchString(q.Symbol) {
		return q, invalid("symbol must look like EXCHANGE:TICKER")
	}
	if _, ok := QuizTimeframes[q.TF]; !ok {
		return q, invalid("tf must be 15m, 1h, 4h, 12h or 1d")
	}
	if q.Mode != QuizResolved && q.Mode != QuizLive {
		return q, invalid("mode must be resolved or live")
	}
	if q.CutoffAt.IsZero() || q.OutcomeUntil.IsZero() {
		return q, invalid("cutoff_at and outcome_until are required")
	}
	if q.OutcomeUntil.Before(q.CutoffAt) {
		return q, invalid("outcome_until must not be before cutoff_at")
	}
	if q.AnswerUntil != nil {
		if q.AnswerUntil.After(q.OutcomeUntil) {
			return q, invalid("answer_until은 outcome_until을 넘을 수 없습니다.")
		}
		until := q.AnswerUntil.UTC().Truncate(time.Microsecond)
		switch {
		case !until.After(q.CutoffAt):
			return q, invalid("answer_until은 cutoff_at보다 늦어야 합니다.")
		case !until.After(time.Now()):
			return q, invalid("answer_until은 저장 시각보다 늦어야 합니다.")
		}
		q.AnswerUntil = &until
	}
	if strings.TrimSpace(q.Prompt) == "" || len(q.Prompt) > MaxQuizText {
		return q, invalid("prompt is required, at most %d bytes", MaxQuizText)
	}
	if len(q.SourceRef) > MaxSourceRef {
		return q, invalid("source_ref is at most %d bytes", MaxSourceRef)
	}
	if len(q.RoundKey) > MaxRoundKey {
		return q, invalid("round_key is at most %d bytes", MaxRoundKey)
	}
	if len(q.Items) < 1 || len(q.Items) > MaxQuizItems {
		return q, invalid("a question takes 1 to %d items", MaxQuizItems)
	}
	q.CutoffAt, q.OutcomeUntil = q.CutoffAt.UTC(), q.OutcomeUntil.UTC()
	items := make([]QuizItem, len(q.Items))
	for i, item := range q.Items {
		normalized, err := q.normalizedItem(item)
		if err != nil {
			return q, invalid("item %d: %s", i+1, strings.TrimPrefix(err.Error(), ErrInvalid.Error()+": "))
		}
		items[i] = normalized
	}
	if q.DrillStep != "" {
		if len(items) != 1 {
			return q, invalid("drill_step requires exactly one item")
		}
		item := items[0]
		if !slices.Contains(quizDrillConcepts, item.Concept) {
			return q, invalid("drill_step concept must be one of %s", strings.Join(quizDrillConcepts, ", "))
		}
		switch q.DrillStep {
		case QuizDrillShape:
			if item.Kind != QuizIdentify {
				return q, invalid("drill_step shape requires an identify item")
			}
		case QuizDrillStop, QuizDrillTP1:
			var key levelKey
			if item.Kind != QuizLevel || json.Unmarshal(item.AnswerKey, &key) != nil || key.Field != q.DrillStep {
				return q, invalid("drill_step %s requires a level item with that field", q.DrillStep)
			}
		default:
			return q, invalid("drill_step must be shape, stop or tp1")
		}
	}
	q.Items = items
	return q, nil
}

func (q QuizQuestion) normalizedItem(item QuizItem) (QuizItem, error) {
	if !conceptRE.MatchString(item.Concept) {
		return item, invalid("concept must match %s", conceptRE)
	}
	if !slices.Contains(QuizKinds, item.Kind) {
		return item, invalid("kind must be one of %s", strings.Join(QuizKinds, ", "))
	}
	if len(item.LectureTags) > MaxQuizTags {
		return item, invalid("at most %d lecture_tags", MaxQuizTags)
	}
	tags := []int32{}
	for _, tag := range item.LectureTags {
		if tag < 1 || tag > MaxQuizLectureTag || slices.Contains(tags, tag) {
			return item, invalid("lecture_tags are distinct numbers from 1 to %d", MaxQuizLectureTag)
		}
		tags = append(tags, tag)
	}
	item.LectureTags = tags
	if len(item.Explanation) > MaxQuizText {
		return item, invalid("explanation is at most %d bytes", MaxQuizText)
	}
	var err error
	if item.Focus, err = q.normalizedFocus(item.Focus); err != nil {
		return item, err
	}
	var evidence quizEvidence
	if err := decodeObject(item.Evidence, &evidence); err != nil {
		return item, invalid("evidence is {anchors:[{bar_open_at, price?, price_high?, kind?, label?}]}")
	}
	if evidence.FirstHit != nil {
		return item, invalid("first_hit is declared on the item, not in its evidence")
	}
	if len(evidence.Anchors) == 0 {
		return item, invalid("evidence needs at least one anchor")
	}
	if err := normalizeEvidenceAnchors(evidence.Anchors); err != nil {
		return item, err
	}
	if item.Evidence, err = json.Marshal(evidence); err != nil {
		return item, err
	}
	if IsQuizStock(q.Symbol) && declaresFirstHit(item.FirstHit) {
		return item, invalid(stockFirstHitError)
	}
	if item.AnswerKey, err = q.normalizedKey(item); err != nil {
		return item, err
	}
	if item.FirstHit, err = normalizeFirstHit(item); err != nil {
		return item, err
	}
	if err := item.normalizeText(); err != nil {
		return item, err
	}
	// A declared first_hit is stored in the item's evidence, the item's own JSON
	// column, so the quiz tables keep their schema.
	if item.FirstHit != nil {
		evidence.FirstHit = item.FirstHit
		if item.Evidence, err = json.Marshal(evidence); err != nil {
			return item, err
		}
	}
	return item, nil
}

// normalizedKey validates the answer key for the item's kind.
func (q QuizQuestion) normalizedKey(item QuizItem) (json.RawMessage, error) {
	switch item.Kind {
	case QuizIdentify:
		var in identifyKeyIn
		if err := decodeObject(item.AnswerKey, &in); err != nil {
			return nil, invalid("an identify key is {concept, anchors:[{bar_open_at, price?}], tolerance_pct?}")
		}
		k := identifyKey{Concept: in.Concept, Anchors: in.Anchors}
		if k.Concept != item.Concept {
			return nil, invalid("the key's concept must be the item's concept")
		}
		if len(k.Anchors) == 0 {
			return nil, invalid("an identify key needs at least one anchor")
		}
		if err := normalizeAnchors(k.Anchors); err != nil {
			return nil, err
		}
		step := QuizTimeframes[q.TF]
		aroundTheClock := strings.HasPrefix(q.Symbol, "BINANCE:") || strings.HasPrefix(q.Symbol, "UPBIT:")
		for _, a := range k.Anchors {
			if aroundTheClock {
				// A bar that has not closed by the cutoff is still open and hidden
				// from the operator.
				if a.BarOpenAt.Add(step).After(q.CutoffAt) {
					return nil, invalid("identify anchors must be on bars that have closed by cutoff_at")
				}
				continue
			}
			// A bar that opens at or after the cutoff is hidden from the operator.
			if !a.BarOpenAt.Before(q.CutoffAt) {
				return nil, invalid("identify anchors must be on bars that open before cutoff_at")
			}
		}
		var err error
		if k.TolerancePct, err = identifyTolerance(in.TolerancePct); err != nil {
			return nil, err
		}
		return json.Marshal(k)

	case QuizLevel:
		var in levelKeyIn
		if err := decodeObject(item.AnswerKey, &in); err != nil {
			return nil, invalid("a level key is {field, price, tolerance_pct?}")
		}
		if !slices.Contains(QuizLevelFields, in.Field) {
			return nil, invalid("field must be one of %s", strings.Join(QuizLevelFields, ", "))
		}
		if _, ok := positiveDecimal(in.Price); !ok {
			return nil, invalid("price must be a positive decimal string")
		}
		tol, err := levelTolerance(in.TolerancePct)
		if err != nil {
			return nil, err
		}
		return json.Marshal(levelKey{Field: in.Field, Price: in.Price, TolerancePct: tol})

	case QuizNumber:
		var in numberKeyIn
		if err := decodeObject(item.AnswerKey, &in); err != nil {
			return nil, invalid("a number key is {field, value, tolerance_pct?, unit?}")
		}
		if !slices.Contains(QuizNumberFields, in.Field) {
			return nil, invalid("field must be one of %s", strings.Join(QuizNumberFields, ", "))
		}
		if _, ok := numberDecimal(in.Value); !ok {
			return nil, invalid("value must be a decimal string")
		}
		tol, err := identifyTolerance(in.TolerancePct)
		if err != nil {
			return nil, err
		}
		unit := strings.TrimSpace(in.Unit)
		if len([]rune(unit)) > MaxQuizUnit || strings.ContainsAny(unit, "\n\v\f\r\u0085\u2028\u2029") {
			return nil, invalid("unit is one line of at most %d characters", MaxQuizUnit)
		}
		return json.Marshal(numberKey{Field: in.Field, Value: in.Value, TolerancePct: tol, Unit: unit})

	case QuizYesNo:
		var k yesNoValue
		if err := decodeObject(item.AnswerKey, &k); err != nil || k.Value == nil {
			return nil, invalid("a yes_no key is {value: true or false}")
		}
		return json.Marshal(k)

	case QuizChoice:
		var k choiceKey
		if err := decodeObject(item.AnswerKey, &k); err != nil {
			return nil, invalid("a choice key is {options:[...], correct:[index,...]}")
		}
		if len(k.Options) < 2 || len(k.Options) > MaxQuizOptions {
			return nil, invalid("a choice takes 2 to %d options", MaxQuizOptions)
		}
		for i, option := range k.Options {
			if strings.TrimSpace(option) == "" || len(option) > MaxQuizOption || slices.Contains(k.Options[:i], option) {
				return nil, invalid("options are distinct texts of at most %d bytes", MaxQuizOption)
			}
		}
		if err := normalizeChoice(k.Correct, len(k.Options)); err != nil {
			return nil, err
		}
		return json.Marshal(k)

	case QuizPlan:
		var k planKey
		if err := decodeObject(item.AnswerKey, &k); err != nil {
			return nil, invalid("a plan key is {entry, stop, tp1, tp2?, r?, decision, tolerance_pct?:{entry?, stop?, tp1?, tp2?}}")
		}
		return normalizePlanKey(k)

	case QuizFree:
		var k freeValue
		if err := decodeObject(item.AnswerKey, &k); err != nil || len(k.Text) > MaxQuizText {
			return nil, invalid("a free key is {} or {text}, text at most %d bytes", MaxQuizText)
		}
		return json.Marshal(k)

	case QuizOutcomeGuess:
		var k outcomeValue
		if err := decodeObject(item.AnswerKey, &k); err != nil {
			return nil, invalid("an outcome_guess key is {direction, first_hit?}")
		}
		if IsQuizStock(q.Symbol) && k.FirstHit != "" {
			return nil, invalid(stockFirstHitError)
		}
		if k.FirstHit != "" && declaresFirstHit(item.FirstHit) {
			return nil, invalid("an outcome_guess key holds no first_hit when the item declares one")
		}
		if err := checkFirstHit(k.FirstHit); err != nil {
			return nil, err
		}
		// A live window is not over, so its direction may be left out.
		if k.Direction == "" && q.Mode == QuizLive {
			return json.Marshal(k)
		}
		if err := checkOutcome(k); err != nil {
			return nil, err
		}
		return json.Marshal(k)
	}
	return nil, invalid("unknown kind")
}

func normalizePlanKey(k planKey) (json.RawMessage, error) {
	if !slices.Contains(quizDecisions, k.Decision) {
		return nil, invalid("decision must be enter, wait or pass")
	}
	prices := map[string]*big.Rat{}
	tolerances := map[string]string{}
	for _, name := range quizPlanPrices {
		value, given := k.price(name), k.TolerancePct[name]
		if value == "" && name == "tp2" && given == "" {
			continue
		}
		price, ok := positiveDecimal(value)
		if !ok {
			return nil, invalid("%s must be a positive decimal string", name)
		}
		var err error
		if tolerances[name], err = tolerance(given); err != nil {
			return nil, err
		}
		prices[name] = price
	}
	for name := range k.TolerancePct {
		if _, ok := tolerances[name]; !ok {
			return nil, invalid("tolerance_pct names a price the key does not have")
		}
	}
	// A long has its stop below the entry and its targets rising above it; a
	// short is the mirror.
	side := prices["tp1"].Cmp(prices["entry"])
	if side == 0 || prices["entry"].Cmp(prices["stop"]) != side ||
		(prices["tp2"] != nil && prices["tp2"].Cmp(prices["tp1"]) != side) {
		return nil, invalid("entry, stop and targets must be ordered as a long or a short plan")
	}
	if k.R != "" {
		stated, ok := positiveDecimal(k.R)
		computed, _ := planR(k.planValue)
		if !ok || !closeR(stated, computed) {
			return nil, invalid("r must be the key's reward to risk, |tp1-entry|/|entry-stop|, within 0.1")
		}
	}
	k.TolerancePct = tolerances
	return json.Marshal(k)
}

func checkOutcome(v outcomeValue) error {
	if !slices.Contains(quizDirections, v.Direction) {
		return invalid("direction must be up, down or range")
	}
	return checkFirstHit(v.FirstHit)
}

// checkFirstHit validates a given first_hit; an empty one follows the
// direction rule alone.
func checkFirstHit(firstHit string) error {
	if firstHit != "" && !slices.Contains(quizFirstHits, firstHit) {
		return invalid("first_hit must be target, stop or none")
	}
	return nil
}

// normalizeChoice checks and sorts the chosen option indexes, counted from 0.
func normalizeChoice(picked []int, options int) error {
	slices.Sort(picked)
	if len(picked) == 0 {
		return invalid("correct needs at least one option index")
	}
	for i, p := range picked {
		if p < 0 || p >= options || (i > 0 && picked[i-1] == p) {
			return invalid("correct holds distinct option indexes from 0 to %d", options-1)
		}
	}
	return nil
}

func normalizeAnchors(anchors []QuizAnchor) error {
	if len(anchors) > MaxQuizAnchors {
		return invalid("at most %d anchors", MaxQuizAnchors)
	}
	for i := range anchors {
		if err := normalizeAnchor(&anchors[i]); err != nil {
			return err
		}
	}
	return nil
}

func normalizeAnchor(a *QuizAnchor) error {
	if a.BarOpenAt.IsZero() || a.BarOpenAt.Nanosecond() != 0 {
		return invalid("an anchor needs bar_open_at, a bar open time in whole seconds")
	}
	a.BarOpenAt = a.BarOpenAt.UTC()
	if a.Price == "" {
		return nil
	}
	if _, ok := positiveDecimal(a.Price); !ok {
		return invalid("an anchor price must be a positive decimal string")
	}
	return nil
}

// normalizeEvidenceAnchors applies the anchor rules and those of the fields
// only evidence has.
func normalizeEvidenceAnchors(anchors []QuizEvidenceAnchor) error {
	if len(anchors) > MaxQuizAnchors {
		return invalid("at most %d anchors", MaxQuizAnchors)
	}
	for i := range anchors {
		a := &anchors[i]
		if err := normalizeAnchor(&a.QuizAnchor); err != nil {
			return err
		}
		if a.PriceHigh != "" {
			high, ok := positiveDecimal(a.PriceHigh)
			if !ok {
				return invalid("an anchor price_high must be a positive decimal string")
			}
			price, ok := positiveDecimal(a.Price)
			if !ok {
				return invalid("an anchor price_high needs a price, the bottom of the zone")
			}
			if high.Cmp(price) < 0 {
				return invalid("an anchor price_high must not be below its price")
			}
		}
		switch a.Kind {
		case "", "bar":
		case "zone":
			if a.Price == "" || a.PriceHigh == "" {
				return invalid("an anchor of kind zone needs price and price_high")
			}
		case "wick", "level", "entry", "stop", "target":
			if a.Price == "" {
				return invalid("an anchor of kind %s needs a price", a.Kind)
			}
		default:
			return invalid("an anchor kind must be one of %s", strings.Join(QuizAnchorKinds, ", "))
		}
		if utf8.RuneCountInString(a.Label) > MaxQuizLabel || strings.ContainsAny(a.Label, "\n\v\f\r\u0085\u2028\u2029") {
			return invalid("an anchor label is one line of at most %d characters", MaxQuizLabel)
		}
	}
	return nil
}

// levelTolerance reads a level key's tolerance_pct: identifyTolerance, except
// that a decimal string equal to zero stays accepted as the exact-match
// tolerance of the keys the previous save path stored.
func levelTolerance(raw json.RawMessage) (string, error) {
	text := strings.TrimSpace(string(raw))
	if strings.HasPrefix(text, `"`) {
		var value string
		if json.Unmarshal(raw, &value) == nil && len(value) <= 20 && decimalRE.MatchString(value) {
			if r, ok := new(big.Rat).SetString(value); ok && r.Sign() == 0 {
				return value, nil
			}
		}
	}
	return identifyTolerance(raw)
}

// identifyTolerance reads an identify or number key's tolerance_pct: a JSON
// number or a decimal string, from above 0 to 5. Absent or null is the default.
func identifyTolerance(raw json.RawMessage) (string, error) {
	text := strings.TrimSpace(string(raw))
	if text == "" || text == "null" {
		return DefaultTolerancePct, nil
	}
	if strings.HasPrefix(text, `"`) {
		if err := json.Unmarshal(raw, &text); err != nil {
			return "", invalid("tolerance_pct is a number from above 0 to 5")
		}
		if text == "" {
			return DefaultTolerancePct, nil
		}
	}
	value, ok := new(big.Rat).SetString(text)
	if !decimalRE.MatchString(text) || !ok || value.Sign() <= 0 || value.Cmp(big.NewRat(5, 1)) > 0 || len(text) > 20 {
		return "", invalid("tolerance_pct is a number from above 0 to 5")
	}
	return text, nil
}

// numberDecimal reads a number item's value: a non-negative decimal string.
func numberDecimal(text string) (*big.Rat, bool) {
	value, ok := new(big.Rat).SetString(text)
	if !decimalRE.MatchString(text) || !ok || len(text) > 40 {
		return nil, false
	}
	return value, true
}

func tolerance(pct string) (string, error) {
	if pct == "" {
		return DefaultTolerancePct, nil
	}
	value, ok := new(big.Rat).SetString(pct)
	if !decimalRE.MatchString(pct) || !ok || value.Cmp(big.NewRat(100, 1)) > 0 || len(pct) > 20 {
		return "", invalid("tolerance_pct must be a decimal string from 0 to 100")
	}
	return pct, nil
}

// decodeObject reads exactly one JSON object with no unknown field.
func decodeObject(raw json.RawMessage, v any) error {
	if trimmed := bytes.TrimSpace(raw); len(trimmed) == 0 || trimmed[0] != '{' {
		return errors.New("not a JSON object")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return err
	}
	if _, err := d.Token(); err != io.EOF {
		return errors.New("data after the object")
	}
	return nil
}

// NormalizedQuizAnswer validates an answer against its item's kind and key and
// returns its canonical JSON. It never compares the answer with the key.
func NormalizedQuizAnswer(kind string, key, answer json.RawMessage) (json.RawMessage, error) {
	switch kind {
	case QuizIdentify:
		var in identifyAnswerIn
		if err := decodeObject(answer, &in); err != nil || !conceptRE.MatchString(in.Concept) {
			return nil, invalid("an identify answer is {concept, anchors:[{bar_open_at, price?}]}, concept matching %s", conceptRE)
		}
		a := identifyAnswer{Concept: in.Concept, Anchors: []QuizAnchor{}}
		for _, anchor := range in.Anchors {
			a.Anchors = append(a.Anchors, anchor.QuizAnchor)
		}
		if err := normalizeAnchors(a.Anchors); err != nil {
			return nil, err
		}
		return json.Marshal(a)

	case QuizLevel:
		var k levelKey
		if err := json.Unmarshal(key, &k); err != nil {
			return nil, err
		}
		var a levelAnswer
		if err := decodeObject(answer, &a); err != nil || a.Field != k.Field {
			return nil, invalid("a level answer is {field, price} with field %s", k.Field)
		}
		if _, ok := positiveDecimal(a.Price); !ok {
			return nil, invalid("price must be a positive decimal string")
		}
		return json.Marshal(a)

	case QuizNumber:
		var k numberKey
		if err := json.Unmarshal(key, &k); err != nil {
			return nil, err
		}
		var a numberAnswer
		if err := decodeObject(answer, &a); err != nil || a.Field != k.Field {
			return nil, invalid("a number answer is {field, value} with field %s", k.Field)
		}
		if _, ok := numberDecimal(a.Value); !ok {
			return nil, invalid("value must be a decimal string")
		}
		return json.Marshal(a)

	case QuizYesNo:
		var a yesNoValue
		if err := decodeObject(answer, &a); err != nil || a.Value == nil {
			return nil, invalid("a yes_no answer is {value: true or false}")
		}
		return json.Marshal(a)

	case QuizChoice:
		var k choiceKey
		if err := json.Unmarshal(key, &k); err != nil {
			return nil, err
		}
		var a choiceAnswer
		if err := decodeObject(answer, &a); err != nil {
			return nil, invalid("a choice answer is {correct:[index,...]}")
		}
		if err := normalizeChoice(a.Correct, len(k.Options)); err != nil {
			return nil, err
		}
		return json.Marshal(a)

	case QuizPlan:
		var a planValue
		if err := decodeObject(answer, &a); err != nil || !slices.Contains(quizDecisions, a.Decision) {
			return nil, invalid("a plan answer is {entry, stop, tp1, tp2?, r?, decision}, decision enter, wait or pass")
		}
		for _, value := range []string{a.Entry, a.Stop, a.TP1, a.TP2, a.R} {
			if value == "" {
				continue
			}
			if _, ok := positiveDecimal(value); !ok {
				return nil, invalid("plan prices and r are positive decimal strings")
			}
		}
		return json.Marshal(a)

	case QuizFree:
		var a freeValue
		if err := decodeObject(answer, &a); err != nil || strings.TrimSpace(a.Text) == "" || len(a.Text) > MaxQuizText {
			return nil, invalid("a free answer is {text}, at most %d bytes", MaxQuizText)
		}
		return json.Marshal(a)

	case QuizOutcomeGuess:
		var a outcomeValue
		if err := decodeObject(answer, &a); err != nil {
			return nil, invalid("an outcome_guess answer is {direction, first_hit?}")
		}
		if err := checkOutcome(a); err != nil {
			return nil, err
		}
		return json.Marshal(a)
	}
	return nil, invalid("unknown kind")
}

// QuizAnswer is what a caller records.
type QuizAnswer struct {
	QuestionID int64
	ItemSeq    int
	AnsweredBy string
	Answer     json.RawMessage
	Rationale  string
}

// Validate applies the rules that do not need the item. A rationale is required
// for an identify item, which the database also enforces.
func (a QuizAnswer) Validate(kind string) error {
	if a.AnsweredBy != AnsweredByOperator && a.AnsweredBy != AnsweredByClaudeForOperator {
		return invalid("answered_by must be operator or claude_for_operator")
	}
	if len(a.Rationale) > MaxQuizText {
		return invalid("rationale is at most %d bytes", MaxQuizText)
	}
	if kind == QuizIdentify && strings.TrimSpace(a.Rationale) == "" {
		return invalid("an identify answer needs a rationale, the reason")
	}
	return nil
}

// QuizGrade is a grade a caller records. The server alone writes auto grades.
type QuizGrade struct {
	AnswerID int64
	Grader   string
	Result   string
	Reason   string
}

// Validate checks a caller's grade.
func (g QuizGrade) Validate() error {
	if g.Grader != GraderClaude && g.Grader != GraderOperator {
		return invalid("grader must be claude or operator")
	}
	switch g.Result {
	case ResultCorrect, ResultPartial, ResultIncorrect, ResultUngraded:
	default:
		return invalid("result must be correct, partial, incorrect or ungraded")
	}
	if len(g.Reason) > MaxQuizText {
		return invalid("reason is at most %d bytes", MaxQuizText)
	}
	return nil
}

// QuizFilter selects questions for ListQuizQuestions. Empty fields do not
// filter. Concept and LectureTag together must be met by one item.
type QuizFilter struct {
	RoundKey   string
	Concept    string
	LectureTag int
	Status     string // answered or revealed
	Archived   bool
	Limit      int
}

// Validate checks a list filter.
func (f QuizFilter) Validate() error {
	if len(f.RoundKey) > MaxRoundKey {
		return invalid("round_key is at most %d bytes", MaxRoundKey)
	}
	if f.Concept != "" && !conceptRE.MatchString(f.Concept) {
		return invalid("concept must match %s", conceptRE)
	}
	if f.LectureTag < 0 || f.LectureTag > MaxQuizLectureTag {
		return invalid("lecture_tag is a number from 1 to %d", MaxQuizLectureTag)
	}
	if f.Status != "" && f.Status != QuizAnswered && f.Status != QuizRevealed {
		return invalid("status must be answered or revealed")
	}
	if f.Limit < 0 || f.Limit > MaxListLimit {
		return invalid("limit is 1 to %d", MaxListLimit)
	}
	return nil
}

// QuizSummary is one question of a list. It includes only the count and any
// first_hit prices declared as part of the question; keys and outcomes stay out.
type QuizSummary struct {
	Archive        *QuizArchiveState    `json:"archive,omitempty"`
	ID             int64                `json:"id"`
	CreatedAt      time.Time            `json:"created_at"`
	Author         string               `json:"author,omitempty"`
	StoredAuthor   string               `json:"stored_author,omitempty"`
	Symbol         string               `json:"symbol"`
	TF             string               `json:"tf"`
	CutoffAt       time.Time            `json:"cutoff_at"`
	AnswerUntil    *time.Time           `json:"answer_until,omitempty"`
	Mode           string               `json:"mode"`
	Prompt         string               `json:"prompt"`
	RoundKey       *string              `json:"round_key,omitempty"`
	Status         string               `json:"status"`
	SealedWindow   bool                 `json:"sealed_window"`
	SealedNote     string               `json:"sealed_note,omitempty"`
	ItemCount      int                  `json:"item_count"`
	AnsweredItems  int                  `json:"answered_items"`
	LastAnsweredAt *time.Time           `json:"-"`
	RevealedAt     *time.Time           `json:"revealed_at"`
	FirstHitLevels []QuizFirstHitLevels `json:"first_hit_levels,omitempty"`
	// BoardRound is the round_key of a board row, kept past Blind so the board
	// can order a set. It is never serialized or shown.
	BoardRound string `json:"-"`
}

// QuizFirstHitLevels are declared question prices shown to readers before a
// reveal. They contain no key or decided outcome.
type QuizFirstHitLevels struct {
	Seq    int    `json:"seq"`
	Entry  string `json:"entry"`
	Stop   string `json:"stop"`
	Target string `json:"target"`
}

// QuizFirstHitDecision is a reveal's stored first-hit decision of one item:
// the level the stored bars reached first, or why they did not decide it.
// Never both.
type QuizFirstHitDecision struct {
	Hit    string `json:"hit,omitempty"`
	Reason string `json:"reason,omitempty"`
}

// Blind removes writer metadata until the question is revealed.
func (q QuizSummary) Blind() QuizSummary {
	if q.SealedWindow {
		q.SealedNote = QuizSealedNote
	}
	if q.RevealedAt == nil {
		q.Author, q.StoredAuthor, q.RoundKey = "", "", nil
	}
	return q
}

// QuizQuestionRow is a stored question.
type QuizQuestionRow struct {
	// StoredAuthor is the author the writer saved; Author is the latest
	// correction's author when one exists, else the same value.
	StoredAuthor string
	ID           int64
	CreatedAt    time.Time
	Author       string
	Symbol       string
	TF           string
	CutoffAt     time.Time
	OutcomeUntil time.Time
	AnswerUntil  *time.Time
	Mode         string
	Prompt       string
	SourceRef    *string
	RoundKey     *string
	RequestID    *int64
	SealedWindow bool
}

// QuizItemRow is a stored item.
type QuizItemRow struct {
	Focus            *QuizFocus
	Seq              int
	Concept          string
	LectureTags      []int32
	Kind             string
	AnswerKey        json.RawMessage
	Evidence         json.RawMessage
	Explanation      string
	FirstHit         json.RawMessage
	FirstHitDecision *QuizFirstHitDecision
	Question         string // empty for none
	Hints            []string
}

// QuizAnswerRow is a stored answer.
type QuizAnswerRow struct {
	ID         int64           `json:"id"`
	QuestionID int64           `json:"question_id"`
	ItemSeq    int             `json:"item_seq"`
	CreatedAt  time.Time       `json:"created_at"`
	AnsweredBy string          `json:"answered_by"`
	Answer     json.RawMessage `json:"answer"`
	Rationale  *string         `json:"rationale"`
	// AfterReveal marks an answer made after the reveal: kept, never scored.
	AfterReveal bool  `json:"after_reveal"`
	Late        *bool `json:"late,omitempty"`
}

func (a *QuizAnswerRow) markDeadline(until *time.Time) {
	if until != nil {
		a.Late = new(a.CreatedAt.After(*until))
	}
}

// QuizGradeRow is a stored grade.
type QuizGradeRow struct {
	ID         int64     `json:"id"`
	QuestionID int64     `json:"question_id"`
	ItemSeq    int       `json:"item_seq"`
	AnswerID   int64     `json:"answer_id"`
	CreatedAt  time.Time `json:"created_at"`
	Grader     string    `json:"grader"`
	Result     string    `json:"result"`
	Reason     *string   `json:"reason"`
}

// QuizDetail is everything stored about one question, the answer keys included.
// Show it to a caller only through View. Grades are oldest first.
type QuizDetail struct {
	Archive    *QuizArchiveState
	Question   QuizQuestionRow
	Items      []QuizItemRow
	Answers    []QuizAnswerRow
	Grades     []QuizGradeRow
	RevealedAt *time.Time
}

// Status is open, answered or revealed.
func (d QuizDetail) Status() string {
	switch {
	case d.RevealedAt != nil:
		return QuizRevealed
	case len(d.Answers) > 0:
		return QuizAnswered
	}
	return QuizOpen
}

// UnguessedOutcomes lists the outcome_guess items with no answer made before
// the reveal.
func (d QuizDetail) UnguessedOutcomes() []int {
	var out []int
	for _, item := range d.Items {
		if item.Kind != QuizOutcomeGuess {
			continue
		}
		guessed := slices.ContainsFunc(d.Answers, func(a QuizAnswerRow) bool { return a.ItemSeq == item.Seq && !a.AfterReveal })
		if !guessed {
			out = append(out, item.Seq)
		}
	}
	return out
}

// QuizView is a question as a caller sees it. Before the reveal it is built
// from the question side only: no answer key, evidence or explanation, and not
// the concept, lecture tags or source_ref either, which would give the answer
// away.
type QuizView struct {
	Archive      *QuizArchiveState `json:"archive,omitempty"`
	ID           int64             `json:"id"`
	CreatedAt    time.Time         `json:"created_at"`
	Author       string            `json:"author,omitempty"`
	StoredAuthor string            `json:"stored_author,omitempty"`
	Symbol       string            `json:"symbol"`
	TF           string            `json:"tf"`
	CutoffAt     time.Time         `json:"cutoff_at"`
	OutcomeUntil time.Time         `json:"outcome_until"`
	AnswerUntil  *time.Time        `json:"answer_until,omitempty"`
	Mode         string            `json:"mode"`
	Prompt       string            `json:"prompt"`
	RoundKey     *string           `json:"round_key,omitempty"`
	Status       string            `json:"status"`
	RevealedAt   *time.Time        `json:"revealed_at"`
	SourceRef    *string           `json:"source_ref,omitempty"`
	RequestID    *int64            `json:"request_id,omitempty"`
	SealedWindow bool              `json:"sealed_window"`
	SealedNote   string            `json:"sealed_note,omitempty"`
	Items        []QuizItemView    `json:"items"`
}

// QuizAsk is what an answer to an item holds: the question side of its key.
type QuizAsk struct {
	Fields  []string `json:"fields"`
	Field   string   `json:"field,omitempty"`   // level: which price; number: which quantity
	Unit    string   `json:"unit,omitempty"`    // number: the key's unit
	Options []string `json:"options,omitempty"` // choice
}

// QuizItemView is one item of a QuizView. FirstHit contains declared prices
// before the reveal; the key, evidence and result remain private until then.
type QuizItemView struct {
	Seq              int                   `json:"seq"`
	Kind             string                `json:"kind"`
	Ask              QuizAsk               `json:"ask"`
	Focus            *QuizFocus            `json:"focus,omitempty"`
	Question         string                `json:"question,omitempty"`
	Hints            []string              `json:"hints,omitempty"`
	Answers          []QuizAnswerView      `json:"answers"`
	Concept          string                `json:"concept,omitempty"`
	LectureTags      []int32               `json:"lecture_tags,omitempty"`
	AnswerKey        json.RawMessage       `json:"answer_key,omitempty"`
	Evidence         json.RawMessage       `json:"evidence,omitempty"`
	FirstHit         json.RawMessage       `json:"first_hit_levels,omitempty"`
	FirstHitDecision *QuizFirstHitDecision `json:"first_hit_decision,omitempty"`
	Explanation      *string               `json:"explanation,omitempty"`
}

// QuizAnswerView is a recorded answer. Result, the current grade, and Grades
// appear only after the reveal.
type QuizAnswerView struct {
	QuizAnswerRow
	Result string         `json:"result,omitempty"`
	Grades []QuizGradeRow `json:"grades,omitempty"`
}

// View is the only form of a question that leaves the service.
func (d QuizDetail) View() QuizView {
	q := d.Question
	view := QuizView{
		ID: q.ID, CreatedAt: q.CreatedAt, Symbol: q.Symbol, TF: q.TF,
		CutoffAt: q.CutoffAt, AnswerUntil: q.AnswerUntil, OutcomeUntil: q.OutcomeUntil, Mode: q.Mode, Prompt: q.Prompt,
		Archive: d.Archive, Status: d.Status(), RevealedAt: d.RevealedAt, Items: []QuizItemView{},
	}
	view.SealedWindow = q.SealedWindow
	if q.SealedWindow {
		view.SealedNote = QuizSealedNote
	}
	revealed := d.RevealedAt != nil
	if revealed {
		view.Author, view.StoredAuthor, view.RoundKey, view.SourceRef, view.RequestID = q.Author, q.StoredAuthor, q.RoundKey, q.SourceRef, q.RequestID
	}
	for _, item := range d.Items {
		out := QuizItemView{Seq: item.Seq, Kind: item.Kind, Focus: item.Focus, Ask: quizAsk(item), Answers: []QuizAnswerView{}, FirstHit: item.FirstHit,
			Question: item.Question, Hints: item.Hints}
		if revealed {
			explanation := item.Explanation
			out.Concept, out.LectureTags = item.Concept, item.LectureTags
			out.AnswerKey, out.Evidence, out.Explanation = item.AnswerKey, item.Evidence, &explanation
			out.FirstHitDecision = item.FirstHitDecision
		}
		for _, answer := range d.Answers {
			if answer.ItemSeq != item.Seq {
				continue
			}
			answer.markDeadline(q.AnswerUntil)
			av := QuizAnswerView{QuizAnswerRow: answer}
			if revealed {
				av.Result = ResultUngraded
				// Grades are oldest first, so the last one is current.
				for _, g := range d.Grades {
					if g.AnswerID == answer.ID {
						av.Grades, av.Result = append(av.Grades, g), g.Result
					}
				}
			}
			out.Answers = append(out.Answers, av)
		}
		view.Items = append(view.Items, out)
	}
	return view
}

// quizAsk copies out of a key only what the question asks.
func quizAsk(item QuizItemRow) QuizAsk {
	switch item.Kind {
	case QuizIdentify:
		return QuizAsk{Fields: []string{"concept", "anchors"}}
	case QuizLevel:
		var k levelKey
		_ = json.Unmarshal(item.AnswerKey, &k)
		return QuizAsk{Fields: []string{"field", "price"}, Field: k.Field}
	case QuizNumber:
		var k numberKey
		_ = json.Unmarshal(item.AnswerKey, &k)
		return QuizAsk{Fields: []string{"field", "value"}, Field: k.Field, Unit: k.Unit}
	case QuizYesNo:
		return QuizAsk{Fields: []string{"value"}}
	case QuizChoice:
		var k choiceKey
		_ = json.Unmarshal(item.AnswerKey, &k)
		return QuizAsk{Fields: []string{"correct"}, Options: k.Options}
	case QuizPlan:
		var k planKey
		_ = json.Unmarshal(item.AnswerKey, &k)
		fields := []string{"entry", "stop", "tp1"}
		if k.TP2 != "" {
			fields = append(fields, "tp2")
		}
		if k.R != "" {
			fields = append(fields, "r")
		}
		return QuizAsk{Fields: append(fields, "decision")}
	case QuizFree:
		return QuizAsk{Fields: []string{"text"}}
	case QuizOutcomeGuess:
		var k outcomeValue
		_ = json.Unmarshal(item.AnswerKey, &k)
		fields := []string{"direction"}
		if k.FirstHit != "" || declaresFirstHit(item.FirstHit) {
			fields = append(fields, "first_hit")
		}
		return QuizAsk{Fields: fields}
	}
	return QuizAsk{Fields: []string{}}
}
