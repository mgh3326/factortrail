package bracketplans

import (
	"errors"
	"slices"
	"testing"
	"time"
)

func validTerms(now time.Time) Terms {
	return Terms{
		Account: MockAccount, Market: "kr", Venue: "KRX", Symbol: "005930", Side: "buy", Quantity: "2",
		Entry:     Entry{Type: "limit", Price: "100.00", Trigger: "ask_at_or_below"},
		StopPrice: "99.50", TargetPrice: "101.00", ValidUntil: now.Add(time.Hour),
	}
}

func TestTermsProblemsNameEachBrokenField(t *testing.T) {
	now := time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC)
	good := validTerms(now)
	if problems := good.Problems(now); len(problems) != 0 {
		t.Fatalf("valid terms reported %+v", problems)
	}
	if err := good.Validate(now); err != nil {
		t.Fatalf("valid terms: Validate = %v", err)
	}

	bad := good
	bad.Symbol = "12"
	bad.Quantity = "1.5"
	bad.TargetPrice = "99"
	problems := bad.Problems(now)
	var fields []string
	for _, p := range problems {
		fields = append(fields, p.Field)
		if p.Message == "" {
			t.Errorf("field %s has no message", p.Field)
		}
	}
	for _, want := range []string{"symbol", "quantity", "target_price"} {
		if !slices.Contains(fields, want) {
			t.Errorf("problems %v lack field %q", fields, want)
		}
	}
	if err := bad.Validate(now); !errors.Is(err, ErrInvalid) {
		t.Errorf("invalid terms: Validate = %v, want ErrInvalid", err)
	}
}

func TestTermsProblemsRejectExpiredWindow(t *testing.T) {
	now := time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC)
	expired := validTerms(now)
	expired.ValidUntil = now.Add(-time.Minute)
	problems := expired.Problems(now)
	if len(problems) != 1 || problems[0].Field != "valid_until" {
		t.Fatalf("expired window problems = %+v, want one valid_until problem", problems)
	}
}
