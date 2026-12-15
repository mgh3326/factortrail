package riskreward

import (
	"math/big"
	"reflect"
	"testing"
)

func TestCalculate(t *testing.T) {
	for _, tc := range []struct {
		market, side, stop, target, cost, qty, loss string
	}{
		{"kr", "long", "90", "120", "0.25", "9", "92.25"},
		{"us", "short", "110", "80", "0.1", "9", "90.9"},
		{"upbit", "long", "90", "120", "0.15", "9.85221674", "99.999999911"},
		{"binance", "short", "110", "80", "0.25", "9.75609756", "99.99999999"},
	} {
		t.Run(tc.market, func(t *testing.T) {
			second := "130"
			if tc.side == "short" {
				second = "70"
			}
			out, reason := Calculate(Input{Market: tc.market, Side: tc.side, Entry: "100", Stop: tc.stop,
				Targets: []string{tc.target, second}, Account: "10000"})
			if reason != "" {
				t.Fatal(reason)
			}
			check := func(got *big.Rat, want string) {
				t.Helper()
				r, _ := new(big.Rat).SetString(want)
				if got == nil || got.Cmp(r) != 0 {
					t.Errorf("got %v, want %s", got, want)
				}
			}
			check(out.Risk, "10")
			check(out.Cost, tc.cost)
			check(out.Budget, "100")
			check(out.Quantity, tc.qty)
			check(out.Loss, tc.loss)
			netRisk := new(big.Rat).Add(big.NewRat(10, 1), out.Cost)
			check(out.NetRisk, netRisk.RatString())
			for i, reward := range []int64{20, 30} {
				got := out.Targets[i]
				check(got.Reward, big.NewRat(reward, 1).RatString())
				check(got.Ratio, big.NewRat(reward, 10).RatString())
				check(got.BreakEven, big.NewRat(10, 10+reward).RatString())
				netReward := new(big.Rat).Sub(big.NewRat(reward, 1), out.Cost)
				check(got.NetReward, netReward.RatString())
				check(got.NetRatio, new(big.Rat).Quo(netReward, netRisk).RatString())
			}
		})
	}
}

func TestClosedReasons(t *testing.T) {
	for _, tc := range []struct {
		want Reason
		edit func(*Input)
	}{
		{InvalidMarket, func(i *Input) { i.Market = "other" }},
		{InvalidSide, func(i *Input) { i.Side = "" }},
		{InvalidEntry, func(i *Input) { i.Entry = "1e2" }},
		{InvalidStop, func(i *Input) { i.Stop = "0" }},
		{ZeroRisk, func(i *Input) { i.Stop = "100.00" }},
		{WrongStopSide, func(i *Input) { i.Stop = "101" }},
		{WrongStopSide, func(i *Input) { i.Side = "short" }},
		{InvalidTargets, func(i *Input) { i.Targets = nil }},
		{InvalidTargets, func(i *Input) { i.Targets = []string{"101", "102", "103"} }},
		{InvalidTarget, func(i *Input) { i.Targets = []string{"120", "1/2"} }},
		{WrongTargetSide, func(i *Input) { i.Targets[0] = "100" }},
		{WrongTargetSide, func(i *Input) { i.Stop, i.Side = "110", "short" }},
		{InvalidAccount, func(i *Input) { i.Account = "-1" }},
		{InvalidPercent, func(i *Input) { i.RiskPercent = "101" }},
	} {
		t.Run(string(tc.want), func(t *testing.T) {
			in := Input{Market: "kr", Side: "long", Entry: "100", Stop: "90", Targets: []string{"120"}}
			tc.edit(&in)
			if out, reason := Calculate(in); reason != tc.want || !reflect.DeepEqual(out, Result{}) {
				t.Fatalf("got %+v / %s, want no values / %s", out, reason, tc.want)
			}
		})
	}
}

func TestCalculateBudgetAndNegativeNetReward(t *testing.T) {
	in := Input{Market: "us", Side: "long", Entry: "100", Stop: "99.5", Targets: []string{"100.01"}}
	out, reason := Calculate(in)
	if reason != "" || out.Budget != nil || out.Quantity != nil || out.Loss != nil ||
		out.Targets[0].NetRatio.RatString() != "-3/20" {
		t.Fatalf("unexpected preview: %+v / %s", out, reason)
	}
	in.Account, in.RiskPercent = "40", "1.25"
	out, reason = Calculate(in)
	if reason != "" || out.Budget.RatString() != "1/2" || out.Quantity.Sign() != 0 || out.Loss.Sign() != 0 {
		t.Fatalf("unexpected sizing: %+v / %s", out, reason)
	}
}
