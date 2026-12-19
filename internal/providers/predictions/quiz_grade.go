package predictions

import (
	"encoding/json"
	"fmt"
	"math/big"
	"slices"
	"strings"
	"time"
)

// Automatic grading: pure functions of a stored key and a stored answer. The
// reasons are shown to the operator, so they are Korean.

// quizAnchorBars is how many bars of the question's timeframe an answer anchor
// may be away from the key anchor it matches.
const quizAnchorBars = 2

// quizRSlack is how far a stated R may be from the computed one.
var quizRSlack = big.NewRat(1, 10)

const reasonUnreadable = "저장된 키나 답을 읽을 수 없음"

// GradeQuizAnswer is the automatic grade of one answer against its item's key.
// ok is false for what is never graded automatically: a free item, and an
// outcome_guess of a live question, whose window was not over when the key was
// written. The rationale is not an input: its text is never auto-graded.
func GradeQuizAnswer(kind, tf, mode string, key, answer json.RawMessage) (result, reason string, ok bool) {
	switch kind {
	case QuizFree:
		return "", "", false
	case QuizOutcomeGuess:
		if mode != QuizResolved {
			return "", "", false
		}
		var k, a outcomeValue
		if !readPair(key, answer, &k, &a) {
			break
		}
		result, reason = gradeOutcome(k, a)
		return result, reason, true
	case QuizIdentify:
		var k identifyKey
		var a identifyAnswer
		step, known := QuizTimeframes[tf]
		if !readPair(key, answer, &k, &a) || !known {
			break
		}
		result, reason = gradeIdentify(k, a, step)
		return result, reason, true
	case QuizLevel:
		var k levelKey
		var a levelAnswer
		if !readPair(key, answer, &k, &a) {
			break
		}
		if a.Field == k.Field && withinPct(a.Price, k.Price, k.TolerancePct) {
			return ResultCorrect, fmt.Sprintf("가격이 허용 오차 %s%% 안", k.TolerancePct), true
		}
		return ResultIncorrect, fmt.Sprintf("가격이 허용 오차 %s%% 밖", k.TolerancePct), true
	case QuizNumber:
		var k numberKey
		var a numberAnswer
		if !readPair(key, answer, &k, &a) {
			break
		}
		if a.Field != k.Field {
			return ResultIncorrect, "항목 불일치", true
		}
		if withinPct(a.Value, k.Value, k.TolerancePct) {
			return ResultCorrect, fmt.Sprintf("숫자가 허용 오차 %s%% 안", k.TolerancePct), true
		}
		return ResultIncorrect, fmt.Sprintf("숫자가 허용 오차 %s%% 밖", k.TolerancePct), true
	case QuizYesNo:
		var k, a yesNoValue
		if !readPair(key, answer, &k, &a) || k.Value == nil || a.Value == nil {
			break
		}
		if *k.Value == *a.Value {
			return ResultCorrect, "답 일치", true
		}
		return ResultIncorrect, "답 불일치", true
	case QuizChoice:
		var k choiceKey
		var a choiceAnswer
		if !readPair(key, answer, &k, &a) {
			break
		}
		slices.Sort(k.Correct)
		slices.Sort(a.Correct)
		if slices.Equal(k.Correct, a.Correct) {
			return ResultCorrect, "선택 일치", true
		}
		return ResultIncorrect, "선택 불일치", true
	case QuizPlan:
		var k planKey
		var a planValue
		if !readPair(key, answer, &k, &a) {
			break
		}
		result, reason = gradePlan(k, a)
		return result, reason, true
	}
	return ResultUngraded, reasonUnreadable, true
}

func readPair(key, answer json.RawMessage, k, a any) bool {
	return json.Unmarshal(key, k) == nil && json.Unmarshal(answer, a) == nil
}

// gradeIdentify: the concept must match, and then every key anchor needs an
// answer anchor near it in time and, when the key names one, in price. One
// answer anchor may serve two key anchors that lie that close together.
func gradeIdentify(k identifyKey, a identifyAnswer, step time.Duration) (string, string) {
	if a.Concept != k.Concept {
		return ResultIncorrect, "개념 불일치"
	}
	matched := 0
	for _, want := range k.Anchors {
		near := func(got QuizAnchor) bool {
			if got.BarOpenAt.Sub(want.BarOpenAt).Abs() > quizAnchorBars*step {
				return false
			}
			return want.Price == "" || withinPct(got.Price, want.Price, k.TolerancePct)
		}
		if slices.ContainsFunc(a.Anchors, near) {
			matched++
		}
	}
	if matched == len(k.Anchors) {
		return ResultCorrect, fmt.Sprintf("개념 일치, 근거 지점 %d/%d 일치", matched, len(k.Anchors))
	}
	return ResultPartial, fmt.Sprintf("개념 일치, 근거 지점 %d/%d만 일치", matched, len(k.Anchors))
}

// gradePlan: the decision must be exact, as the concept of an identify item
// must; then every price of the key is compared within its own tolerance and a
// stated R with the computed one.
func gradePlan(k planKey, a planValue) (string, string) {
	if a.Decision != k.Decision {
		return ResultIncorrect, "진입 결정 불일치"
	}
	var off []string
	for _, name := range quizPlanPrices {
		if want := k.price(name); want != "" && !withinPct(a.price(name), want, k.TolerancePct[name]) {
			off = append(off, name)
		}
	}
	switch {
	case a.R != "":
		// The R of the answer's own plan counts too, so a price inside its
		// tolerance does not fail a correct calculation twice.
		stated, ok := new(big.Rat).SetString(a.R)
		keyR, _ := planR(k.planValue)
		ownR, own := planR(a)
		if !ok || (!closeR(stated, keyR) && (!own || !closeR(stated, ownR))) {
			off = append(off, "r")
		}
	case k.R != "":
		off = append(off, "r")
	}
	if len(off) == 0 {
		return ResultCorrect, "진입 결정과 가격 일치"
	}
	return ResultPartial, "진입 결정 일치, 어긋난 항목: " + strings.Join(off, ", ")
}

// gradeOutcome: direction, and first_hit when the key has one.
func gradeOutcome(k, a outcomeValue) (string, string) {
	if k.Direction == "" {
		return ResultUngraded, "키에 방향이 없음"
	}
	direction := a.Direction == k.Direction
	if k.FirstHit == "" {
		if direction {
			return ResultCorrect, "방향 일치"
		}
		return ResultIncorrect, "방향 불일치"
	}
	firstHit := a.FirstHit == k.FirstHit
	switch {
	case direction && firstHit:
		return ResultCorrect, "방향과 먼저 닿은 쪽 일치"
	case direction:
		return ResultPartial, "방향만 일치"
	case firstHit:
		return ResultPartial, "먼저 닿은 쪽만 일치"
	}
	return ResultIncorrect, "방향과 먼저 닿은 쪽 불일치"
}

// withinPct reports whether got is within pct percent of want, on exact
// decimals. A missing or unreadable value is not.
func withinPct(got, want, pct string) bool {
	g, ok1 := new(big.Rat).SetString(got)
	w, ok2 := new(big.Rat).SetString(want)
	p, ok3 := new(big.Rat).SetString(pct)
	if !ok1 || !ok2 || !ok3 {
		return false
	}
	diff := new(big.Rat).Abs(new(big.Rat).Sub(g, w))
	return new(big.Rat).Mul(diff, big.NewRat(100, 1)).Cmp(new(big.Rat).Mul(p, new(big.Rat).Abs(w))) <= 0
}

// planR is |tp1 - entry| / |entry - stop|; false when a price is missing or the
// stop is at the entry.
func planR(p planValue) (*big.Rat, bool) {
	entry, ok1 := new(big.Rat).SetString(p.Entry)
	stop, ok2 := new(big.Rat).SetString(p.Stop)
	target, ok3 := new(big.Rat).SetString(p.TP1)
	if !ok1 || !ok2 || !ok3 || entry.Cmp(stop) == 0 {
		return new(big.Rat), false
	}
	r := new(big.Rat).Quo(new(big.Rat).Sub(target, entry), new(big.Rat).Sub(entry, stop))
	return r.Abs(r), true
}

func closeR(stated, computed *big.Rat) bool {
	return new(big.Rat).Abs(new(big.Rat).Sub(stated, computed)).Cmp(quizRSlack) <= 0
}
