package boarddata

import (
	"math/big"
	"regexp"
	"strings"
)

var decimalPattern = regexp.MustCompile(`^-?(?:0|[1-9][0-9]*)(?:\.[0-9]+)?$`)

// parseDecimal reads an exact decimal string without ever using float64.
func parseDecimal(value string) (*big.Rat, bool) {
	s := strings.TrimSpace(value)
	if !decimalPattern.MatchString(s) {
		return nil, false
	}
	r, ok := new(big.Rat).SetString(s)
	if !ok {
		return nil, false
	}
	return r, true
}

// canonicalDecimal renders an exact finite decimal with no trailing zeros.
func canonicalDecimal(value string) (string, bool) {
	r, ok := parseDecimal(value)
	if !ok {
		return "", false
	}
	return ratDecimal(r)
}

// canonicalDecimalOr renders a canonical decimal, or the original text when
// it is not one (only synthetic fixtures can reach that path).
func canonicalDecimalOr(value string) string {
	if out, ok := canonicalDecimal(value); ok {
		return out
	}
	return strings.TrimSpace(value)
}

// ratDecimal renders a rational exactly when its denominator has only factors
// 2 and 5. It reports false for a repeating decimal.
func ratDecimal(r *big.Rat) (string, bool) {
	if r == nil {
		return "", false
	}
	if r.Sign() == 0 {
		return "0", true
	}
	num := new(big.Int).Set(r.Num())
	den := new(big.Int).Set(r.Denom())
	two, five, one := big.NewInt(2), big.NewInt(5), big.NewInt(1)
	twos, fives := 0, 0
	rem := new(big.Int)
	for {
		rem.Mod(den, two)
		if rem.Sign() != 0 {
			break
		}
		den.Div(den, two)
		twos++
	}
	for {
		rem.Mod(den, five)
		if rem.Sign() != 0 {
			break
		}
		den.Div(den, five)
		fives++
	}
	if den.Cmp(one) != 0 {
		return "", false
	}
	scale := twos
	if fives > scale {
		scale = fives
	}
	pow10 := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(scale)), nil)
	scaled := new(big.Int).Mul(num, pow10)
	scaled.Div(scaled, r.Denom())
	negative := scaled.Sign() < 0
	if negative {
		scaled.Neg(scaled)
	}
	digits := scaled.String()
	if scale > 0 {
		if len(digits) <= scale {
			digits = strings.Repeat("0", scale-len(digits)+1) + digits
		}
		intPart := digits[:len(digits)-scale]
		frac := strings.TrimRight(digits[len(digits)-scale:], "0")
		if frac != "" {
			digits = intPart + "." + frac
		} else {
			digits = intPart
		}
	}
	if negative {
		return "-" + digits, true
	}
	return digits, true
}

// ratDecimalRounded renders a rational rounded half away from zero to at most
// places fractional digits and trimmed of trailing zeros.
func ratDecimalRounded(r *big.Rat, places int) string {
	if r == nil {
		return ""
	}
	if exact, ok := ratDecimal(r); ok {
		return exact
	}
	negative := r.Sign() < 0
	abs := new(big.Rat).Abs(r)
	pow10 := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(places)), nil)
	scaled := new(big.Int).Mul(abs.Num(), pow10)
	q, rem := new(big.Int).QuoRem(scaled, abs.Denom(), new(big.Int))
	if new(big.Int).Mul(rem, big.NewInt(2)).Cmp(abs.Denom()) >= 0 {
		q.Add(q, big.NewInt(1))
	}
	digits := q.String()
	if places > 0 {
		if len(digits) <= places {
			digits = strings.Repeat("0", places-len(digits)+1) + digits
		}
		intPart := digits[:len(digits)-places]
		frac := strings.TrimRight(digits[len(digits)-places:], "0")
		if frac != "" {
			digits = intPart + "." + frac
		} else {
			digits = intPart
		}
	}
	if negative && digits != "0" {
		return "-" + digits
	}
	return digits
}

func averageDecimal(total, qty *big.Rat) *string {
	if total == nil || qty == nil || qty.Sign() == 0 {
		return nil
	}
	out := ratDecimalRounded(new(big.Rat).Quo(total, qty), 18)
	return &out
}

func ratMul(a, b *big.Rat) *big.Rat {
	return new(big.Rat).Mul(a, b)
}

func ratAdd(a, b *big.Rat) *big.Rat {
	return new(big.Rat).Add(a, b)
}

func ratSub(a, b *big.Rat) *big.Rat {
	return new(big.Rat).Sub(a, b)
}

func zeroRat() *big.Rat { return new(big.Rat) }
