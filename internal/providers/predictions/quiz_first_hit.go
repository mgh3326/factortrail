package predictions

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math/big"
	"strconv"
	"strings"
	"time"
)

// First-hit parts of outcome_guess items (hk 9308). The writer declares the
// entry, stop and target on the item, not in the key, so a live item can
// declare the part before its outcome exists. Once the question is revealed,
// the stored bars of its window decide which level the price reaches first:
// the entry fills first, then the stop or the target, whichever the bars reach
// first; a bar that reaches both counts as the stop; a level never reached, or
// an entry never filled, is none.

const (
	stockFirstHitError = "주식 퀴즈는 거래일 누락 여부를 확인할 수 없어 first_hit을 지원하지 않습니다."
	firstHitStop       = "stop"
	firstHitTarget     = "target"
	firstHitNone       = "none"

	// maxFirstHitBars bounds the window a reveal reads.
	maxFirstHitBars = 2000
)

// firstHitDecl is an item's first_hit declaration: decimal price strings.
type firstHitDecl struct {
	Entry  string `json:"entry"`
	Stop   string `json:"stop"`
	Target string `json:"target"`
}

// declaresFirstHit reports whether an item's raw first_hit names a declaration.
func declaresFirstHit(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 && string(trimmed) != "null"
}

// storedFirstHit reads the declared first_hit out of an item's stored evidence,
// nil when the item declares none.
func storedFirstHit(evidence json.RawMessage) json.RawMessage {
	var e quizEvidence
	if json.Unmarshal(evidence, &e) != nil || !declaresFirstHit(e.FirstHit) {
		return nil
	}
	return e.FirstHit
}

// normalizeFirstHit validates an item's first_hit declaration and returns its
// canonical JSON, or nil when the item declares none.
func normalizeFirstHit(item QuizItem) (json.RawMessage, error) {
	if !declaresFirstHit(item.FirstHit) {
		return nil, nil
	}
	if item.Kind != QuizOutcomeGuess {
		return nil, invalid("first_hit is declared on outcome_guess items only")
	}
	var d firstHitDecl
	if err := decodeObject(item.FirstHit, &d); err != nil {
		return nil, invalid("a first_hit declaration is {entry, stop, target}, each a positive decimal string")
	}
	entry, ok1 := positiveDecimal(d.Entry)
	stop, ok2 := positiveDecimal(d.Stop)
	target, ok3 := positiveDecimal(d.Target)
	if !ok1 || !ok2 || !ok3 {
		return nil, invalid("first_hit entry, stop and target are positive decimal strings")
	}
	// A long has its stop below the entry and its target above it; a short is
	// the mirror.
	side := entry.Cmp(stop)
	if side == 0 || target.Cmp(entry) != side {
		return nil, invalid("first_hit must be ordered as a long or a short: stop, entry, target")
	}
	return json.Marshal(d)
}

// firstHitOf returns the level the bars reach first, bars oldest first.
func firstHitOf(d firstHitDecl, bars []QuizBar) string {
	entry, stop, target := ratOf(d.Entry), ratOf(d.Stop), ratOf(d.Target)
	long := stop.Cmp(entry) < 0
	filled := false
	for _, bar := range bars {
		if bar.NoTrade {
			continue
		}
		low, high := ratOf(bar.Low), ratOf(bar.High)
		filledBeforeBar := filled
		if !filled {
			if low.Cmp(entry) > 0 || high.Cmp(entry) < 0 {
				continue
			}
			filled = true
		}
		// The fill candle's path is unknown: only a touched stop decides there.
		if long {
			if low.Cmp(stop) <= 0 {
				return firstHitStop
			}
			if filledBeforeBar && high.Cmp(target) >= 0 {
				return firstHitTarget
			}
		} else {
			if high.Cmp(stop) >= 0 {
				return firstHitStop
			}
			if filledBeforeBar && low.Cmp(target) <= 0 {
				return firstHitTarget
			}
		}
	}
	return firstHitNone
}

// ratOf reads a decimal string that normalization has already checked.
func ratOf(s string) *big.Rat {
	r, _ := new(big.Rat).SetString(s)
	return r
}

// BarLookup returns the stored closed bars of symbol and tf in [from, until),
// oldest first. Missing or unknown slots are empty bars.
type BarLookup func(ctx context.Context, symbol, tf string, from, until time.Time) ([]QuizBar, error)

// MissingQuizBarReaderError reports a configuration error before a required
// outcome bar read.
type MissingQuizBarReaderError struct {
	Exchange string
}

func (e *MissingQuizBarReaderError) Reader() string {
	switch e.Exchange {
	case "UPBIT":
		return "AT retro (get_bars)"
	case "BINANCE":
		return "Binance public klines"
	default:
		return "chart API"
	}
}

func (e *MissingQuizBarReaderError) Error() string {
	return fmt.Sprintf("configure the %s reader for %s stored bars", e.Reader(), e.Exchange)
}

type barLookupKey struct{}

// WithBarLookup returns ctx carrying the lookup that a reveal grades first_hit
// parts with. A reveal that needs the lookup and finds none fails before it
// writes anything.
func WithBarLookup(ctx context.Context, lookup BarLookup) context.Context {
	return context.WithValue(ctx, barLookupKey{}, lookup)
}

// BarLookupFromContext returns the bar lookup carried by ctx, nil when none is.
func BarLookupFromContext(ctx context.Context) BarLookup {
	lookup, _ := ctx.Value(barLookupKey{}).(BarLookup)
	return lookup
}

// firstHitResult is the decision for one declared part: a level, or the reason
// the stored bars did not decide it, which makes its grade ungraded.
type firstHitResult struct {
	hit    string
	reason string
}

// firstHitsJSON is the stored reveal value: one decision per item that was
// decided, keyed by the item's seq as text. Nothing to decide is an empty
// object.
func firstHitsJSON(hits map[int]firstHitResult) (string, error) {
	out := make(map[string]QuizFirstHitDecision, len(hits))
	for seq, hit := range hits {
		if hit.hit == "" && hit.reason == "" {
			continue
		}
		decision := QuizFirstHitDecision{}
		if hit.reason != "" {
			decision.Reason = hit.reason
		} else {
			decision.Hit = hit.hit
		}
		out[strconv.Itoa(seq)] = decision
	}
	raw, err := json.Marshal(out)
	return string(raw), err
}

// firstHits decides the declared first_hit parts of a resolved question that
// is not revealed yet, from its stored bars over [cutoff_at, outcome_until).
// It returns nil when there is nothing to decide. A bar error fails the call;
// missing bars only leave their parts ungraded.
func (s *Store) firstHits(ctx context.Context, id int64) (map[int]firstHitResult, error) {
	detail, err := s.QuizQuestionByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if detail.RevealedAt != nil || detail.Question.Mode != QuizResolved {
		return nil, nil
	}
	declared := map[int]firstHitDecl{}
	for _, item := range detail.Items {
		if !declaresFirstHit(item.FirstHit) {
			continue
		}
		var d firstHitDecl
		if err := json.Unmarshal(item.FirstHit, &d); err != nil {
			return nil, err
		}
		declared[item.Seq] = d
	}
	if len(declared) == 0 {
		return nil, nil
	}
	bars, reason, err := windowBars(ctx, BarLookupFromContext(ctx), detail.Question)
	if err != nil {
		return nil, err
	}
	out := make(map[int]firstHitResult, len(declared))
	for seq, d := range declared {
		if reason != "" {
			out[seq] = firstHitResult{reason: reason}
			continue
		}
		out[seq] = firstHitResult{hit: firstHitOf(d, bars)}
	}
	return out, nil
}

// QuizFirstHitReadsBars reports whether this question's window requires a bar
// read to decide a declared first-hit part.
func (q QuizQuestionRow) QuizFirstHitReadsBars() bool {
	_, _, reason := firstHitWindow(q)
	return q.Mode == QuizResolved && reason == ""
}

func firstHitWindow(q QuizQuestionRow) (time.Time, time.Time, string) {
	if IsQuizStock(q.Symbol) {
		return time.Time{}, time.Time{}, stockFirstHitError
	}
	step := QuizTimeframes[q.TF]
	if step <= 0 {
		return time.Time{}, time.Time{}, "the timeframe has no bar length"
	}
	// Only whole grid-aligned bars inside the outcome window count.
	first := q.CutoffAt.Truncate(step)
	if first.Before(q.CutoffAt) {
		first = first.Add(step)
	}
	count := q.OutcomeUntil.Sub(first) / step
	if count > maxFirstHitBars {
		return time.Time{}, time.Time{}, fmt.Sprintf("the outcome window holds more than %d bars", maxFirstHitBars)
	}
	if count <= 0 {
		return time.Time{}, time.Time{}, "결과 구간에 온전한 봉이 없어 먼저 닿은 쪽을 판정하지 못함"
	}
	return first, first.Add(count * step), ""
}

// windowBars reads the whole bars of a question's outcome window, oldest first.
// A non-empty reason means the stored bars do not decide the window.
func windowBars(ctx context.Context, lookup BarLookup, q QuizQuestionRow) ([]QuizBar, string, error) {
	first, until, reason := firstHitWindow(q)
	if reason != "" {
		return nil, reason, nil
	}
	if lookup == nil {
		exchange, _, _ := strings.Cut(q.Symbol, ":")
		return nil, "", &MissingQuizBarReaderError{Exchange: exchange}
	}
	count := int(until.Sub(first) / QuizTimeframes[q.TF])
	bars, err := lookup(ctx, q.Symbol, q.TF, first, until)
	if err != nil {
		return nil, "", err
	}
	if len(bars) != count {
		return nil, "저장된 봉이 없는 구간이 있어 먼저 닿은 쪽을 판정하지 못함", nil
	}
	for _, bar := range bars {
		if bar.NoTrade {
			continue
		}
		if _, ok := new(big.Rat).SetString(bar.Low); !ok {
			return nil, "저장된 봉이 없는 구간이 있어 먼저 닿은 쪽을 판정하지 못함", nil
		}
		if _, ok := new(big.Rat).SetString(bar.High); !ok {
			return nil, "저장된 봉이 없는 구간이 있어 먼저 닿은 쪽을 판정하지 못함", nil
		}
	}
	return bars, "", nil
}

// gradeDeclaredOutcome grades an outcome_guess answer whose item declares a
// first_hit part: the direction against the key, and the first_hit against the
// level the stored bars decided.
func gradeDeclaredOutcome(key, answer json.RawMessage, hit firstHitResult) (string, string) {
	if hit.reason != "" {
		return ResultUngraded, hit.reason
	}
	var k, a outcomeValue
	if !readPair(key, answer, &k, &a) {
		return ResultUngraded, reasonUnreadable
	}
	k.FirstHit = hit.hit
	return gradeOutcome(k, a)
}
