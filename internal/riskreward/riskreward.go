// Package riskreward calculates planned and realized trade economics using exact arithmetic.
package riskreward

import (
	"math/big"
	"strings"
)

type Reason string

const (
	InvalidMarket   Reason = "invalid_market"
	InvalidSide     Reason = "invalid_side"
	InvalidEntry    Reason = "invalid_entry"
	InvalidStop     Reason = "invalid_stop"
	ZeroRisk        Reason = "zero_risk"
	WrongStopSide   Reason = "wrong_stop_side"
	InvalidTargets  Reason = "invalid_targets"
	InvalidTarget   Reason = "invalid_target"
	WrongTargetSide Reason = "wrong_target_side"
	InvalidAccount  Reason = "invalid_account"
	InvalidPercent  Reason = "invalid_percent"
)

type Input struct {
	Market, Side, Entry, Stop string
	Targets                   []string
	// Account is optional. RiskPercent defaults to 1 when empty.
	Account, RiskPercent string
}

type Result struct {
	Risk, Cost, NetRisk *big.Rat
	Targets             []Target
	// Sizing values are nil when no account value was supplied.
	Budget, Quantity, Loss *big.Rat
}

type Target struct {
	Reward, Ratio, NetReward, NetRatio, BreakEven *big.Rat
}

// MarketTerms returns the candidate-scoring round-trip cost and lot precision.
func MarketTerms(market string) (bps int64, lotDecimals int, ok bool) {
	switch market {
	case "kr":
		return 25, 0, true
	case "us":
		return 10, 0, true
	case "upbit":
		return 15, 8, true
	case "binance":
		return 25, 8, true
	}
	return 0, 0, false
}

// PositiveDecimal accepts unsigned base-ten prices and amounts.
func PositiveDecimal(s string) (*big.Rat, bool) {
	if strings.Trim(s, "0123456789.") != "" {
		return nil, false
	}
	r, ok := new(big.Rat).SetString(s)
	return r, ok && r.Sign() > 0
}

func ValidPercent(s string) bool {
	p, ok := PositiveDecimal(s)
	return ok && p.Cmp(big.NewRat(100, 1)) <= 0
}

// Calculate returns either a complete preview or a closed reason and no values.
func Calculate(in Input) (Result, Reason) {
	bps, decimals, ok := MarketTerms(in.Market)
	if !ok {
		return Result{}, InvalidMarket
	}
	if in.Side != "long" && in.Side != "short" {
		return Result{}, InvalidSide
	}
	entry, ok := PositiveDecimal(in.Entry)
	if !ok {
		return Result{}, InvalidEntry
	}
	stop, ok := PositiveDecimal(in.Stop)
	if !ok {
		return Result{}, InvalidStop
	}
	risk := new(big.Rat).Sub(entry, stop)
	direction := 1
	if in.Side == "short" {
		direction = -1
	}
	if risk.Sign() == 0 {
		return Result{}, ZeroRisk
	}
	if risk.Sign() != direction {
		return Result{}, WrongStopSide
	}
	if len(in.Targets) < 1 || len(in.Targets) > 2 {
		return Result{}, InvalidTargets
	}
	risk.Abs(risk)
	cost := new(big.Rat).Mul(entry, big.NewRat(bps, 10000))
	out := Result{Risk: risk, Cost: cost, NetRisk: new(big.Rat).Add(risk, cost)}
	for _, raw := range in.Targets {
		target, ok := PositiveDecimal(raw)
		if !ok {
			return Result{}, InvalidTarget
		}
		reward := new(big.Rat).Sub(target, entry)
		if reward.Sign() != direction {
			return Result{}, WrongTargetSide
		}
		reward.Abs(reward)
		netReward := new(big.Rat).Sub(reward, cost)
		out.Targets = append(out.Targets, Target{
			Reward: reward, Ratio: new(big.Rat).Quo(reward, risk),
			NetReward: netReward, NetRatio: new(big.Rat).Quo(netReward, out.NetRisk),
			BreakEven: new(big.Rat).Quo(risk, new(big.Rat).Add(risk, reward)),
		})
	}
	percent := big.NewRat(1, 1)
	if in.RiskPercent != "" {
		if !ValidPercent(in.RiskPercent) {
			return Result{}, InvalidPercent
		}
		percent, _ = PositiveDecimal(in.RiskPercent)
	}
	if in.Account != "" {
		account, ok := PositiveDecimal(in.Account)
		if !ok {
			return Result{}, InvalidAccount
		}
		out.Budget = new(big.Rat).Mul(account, new(big.Rat).Quo(percent, big.NewRat(100, 1)))
		scale := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(decimals)), nil)
		lots := new(big.Rat).Quo(out.Budget, out.NetRisk)
		lots.Mul(lots, new(big.Rat).SetInt(scale))
		out.Quantity = new(big.Rat).SetFrac(new(big.Int).Quo(lots.Num(), lots.Denom()), scale)
		out.Loss = new(big.Rat).Mul(out.Quantity, out.NetRisk)
	}
	return out, ""
}
