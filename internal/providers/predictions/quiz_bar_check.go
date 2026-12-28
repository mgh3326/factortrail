package predictions

import (
	"context"
	"encoding/json"
	"math/big"
	"time"
)

// QuizBar is the price range of a verified stored bar.
type QuizBar struct {
	Low, High string
	NoTrade   bool
}

// CheckQuizBars checks the evidence and identify-key anchors against stored
// closed bars, and level prices against the envelope of their cited bars.
// Call with a normalized question.
func (q QuizQuestion) CheckQuizBars(ctx context.Context, lookup func(context.Context, time.Time) (QuizBar, error)) error {
	type bounds struct{ low, high *big.Rat }
	cache := make(map[time.Time]bounds)
	check := func(a QuizAnchor) (bounds, error) {
		open := a.BarOpenAt.UTC()
		b, ok := cache[open]
		if !ok {
			bar, err := lookup(ctx, open)
			if err != nil {
				return bounds{}, err
			}
			low, haveLow := new(big.Rat).SetString(bar.Low)
			high, haveHigh := new(big.Rat).SetString(bar.High)
			if !haveLow || !haveHigh || low.Cmp(high) > 0 {
				return bounds{}, invalid("no stored closed bar for anchor at %s", open.Format(time.RFC3339Nano))
			}
			b = bounds{low, high}
			cache[open] = b
		}
		if a.Price != "" && !quizPriceInRange(a.Price, b.low, b.high) {
			return bounds{}, invalid("anchor price is outside its bar at %s", open.Format(time.RFC3339Nano))
		}
		return b, nil
	}
	for _, item := range q.Items {
		var evidence quizEvidence
		if err := json.Unmarshal(item.Evidence, &evidence); err != nil {
			return err
		}
		var low, high *big.Rat
		for _, a := range evidence.Anchors {
			b, err := check(a.QuizAnchor)
			if err != nil {
				return err
			}
			if IsQuizStock(q.Symbol) && a.PriceHigh != "" && !quizPriceInRange(a.PriceHigh, b.low, b.high) {
				return invalid("anchor price_high is outside its bar at %s", a.BarOpenAt.Format(time.RFC3339Nano))
			}
			if low == nil || b.low.Cmp(low) < 0 {
				low = b.low
			}
			if high == nil || b.high.Cmp(high) > 0 {
				high = b.high
			}
		}
		switch item.Kind {
		case QuizIdentify:
			var key identifyKey
			if err := json.Unmarshal(item.AnswerKey, &key); err != nil {
				return err
			}
			for _, a := range key.Anchors {
				if _, err := check(a); err != nil {
					return err
				}
			}
		case QuizLevel:
			var key levelKey
			if err := json.Unmarshal(item.AnswerKey, &key); err != nil {
				return err
			}
			if low == nil || !quizPriceInRange(key.Price, low, high) {
				return invalid("level price is outside the range of the evidence bars")
			}
		}
	}
	return nil
}

func quizPriceInRange(text string, low, high *big.Rat) bool {
	price, ok := new(big.Rat).SetString(text)
	return ok && price.Cmp(low) >= 0 && price.Cmp(high) <= 0
}
