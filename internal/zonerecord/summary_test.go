package zonerecord

import (
	"math/big"
	"slices"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/zonev1"
)

// sampleStart is the Monday of the first week of the synthetic records.
var sampleStart = time.Date(2027, 1, 4, 0, 0, 0, 0, time.UTC)

// judged is a closed eligible record confirmed at and touched an hour later.
func judged(symbol string, at time.Time, net string) Record {
	touched := at.Add(time.Hour)
	return Record{
		Candidate: Candidate{Symbol: symbol, FormedOpen: at.Add(-time.Hour), ConfirmedAt: at},
		Outcome: &Outcome{State: zonev1.Closed, Exit: zonev1.ExitStopped, TouchOpen: &touched,
			Eligible: true, GrossR: net, NetR: net},
	}
}

// judgedRecords holds count judged trades, a day apart, so 50 span eight weeks.
func judgedRecords(count int, net func(i int) string) []Record {
	out := make([]Record, count)
	for i := range out {
		out[i] = judged("BTCUSDT", sampleStart.AddDate(0, 0, i), net(i))
	}
	return out
}

func same(net string) func(int) string { return func(int) string { return net } }

func summarize(t *testing.T, records []Record) Summary {
	t.Helper()
	got, err := Summarize(records)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func sameInterval(a, b *Interval) bool {
	return a != nil && b != nil && a.Low.Cmp(b.Low) == 0 && a.High.Cmp(b.High) == 0
}

// Acceptance 1.
func TestZoneEveryStateFallsInOneGroup(t *testing.T) {
	outcome := func(state string, eligible bool) *Outcome {
		touched := sampleStart
		o := &Outcome{State: state, Eligible: eligible, TouchOpen: &touched, GrossR: "1", NetR: "1"}
		if !eligible {
			o.Reason = zonev1.ReasonRewardTooSmall
		}
		return o
	}
	for _, c := range []struct {
		name    string
		outcome *Outcome
		group   Group
	}{
		{"no outcome", nil, GroupWaiting},
		{"unfilled eligible", outcome(zonev1.Unfilled, true), GroupUnfilled},
		{"unfilled ineligible", outcome(zonev1.Unfilled, false), GroupUnfilled},
		{"gap eligible", outcome(zonev1.GapMinutes, true), GroupGap},
		{"gap ineligible", outcome(zonev1.GapMinutes, false), GroupGap},
		{"closed ineligible", outcome(zonev1.Closed, false), GroupIneligible},
		{"closed eligible", outcome(zonev1.Closed, true), GroupJudged},
	} {
		record := Record{Candidate: Candidate{Symbol: "BTCUSDT", ConfirmedAt: sampleStart}, Outcome: c.outcome}
		if got := GroupOf(record); got != c.group {
			t.Errorf("%s: group %s, want %s", c.name, got, c.group)
		}
		got := summarize(t, []Record{record})
		total := 0
		for _, n := range got.Counts {
			total += n
		}
		if total != 1 || got.Counts[c.group] != 1 {
			t.Errorf("%s: counts %v", c.name, got.Counts)
		}
		counted := c.group == GroupJudged
		if (got.Sample == 1) != counted || (got.MeanNet != nil) != counted || (got.MeanGross != nil) != counted || got.Wins+got.Losses != got.Sample {
			t.Errorf("%s: sample %d, means %v %v", c.name, got.Sample, got.MeanNet, got.MeanGross)
		}
		if reasons := got.Ineligible[zonev1.ReasonRewardTooSmall]; (reasons == 1) != (c.group == GroupIneligible) {
			t.Errorf("%s: reasons %v", c.name, got.Ineligible)
		}
	}
}

// Acceptance 2.
func TestZoneSampleIsFiftyByTouchTime(t *testing.T) {
	records := judgedRecords(SampleSize-1, same("0.5"))
	if got := summarize(t, records); got.Sample != 49 || got.Verdict != VerdictNone {
		t.Fatalf("49 trades: %+v", got)
	}
	records = judgedRecords(SampleSize, same("0.5"))
	full := summarize(t, records)
	if full.Sample != 50 || full.Verdict != VerdictProfit || full.Interval == nil {
		t.Fatalf("50 trades: %+v", full)
	}

	lastTouch := *records[SampleSize-1].Outcome.TouchOpen
	waiting := func(confirmed time.Time) Record {
		return Record{Candidate: Candidate{Symbol: "ETHUSDT", ConfirmedAt: confirmed}}
	}
	for name, confirmed := range map[string]time.Time{
		"confirmed long before":            sampleStart,
		"confirmed at the 50th touch time": lastTouch,
	} {
		if got := summarize(t, append(slices.Clone(records), waiting(confirmed))); got.Verdict != VerdictNone || got.Sample != 50 {
			t.Errorf("%s and unresolved: %+v", name, got)
		}
	}
	if got := summarize(t, append(slices.Clone(records), waiting(lastTouch.Add(time.Hour)))); got.Verdict != VerdictProfit {
		t.Errorf("unresolved zone confirmed after the 50th touch: %+v", got)
	}

	later := judged("ETHUSDT", sampleStart.AddDate(0, 0, 90), "-40")
	got := summarize(t, append([]Record{later}, records...))
	if got.Sample != 50 || got.Later != 1 || got.Verdict != full.Verdict || !sameInterval(got.Interval, full.Interval) ||
		got.MeanNet.Cmp(full.MeanNet) != 0 || got.Wins != full.Wins || got.Weeks != full.Weeks {
		t.Errorf("a 51st trade changed the sample: %+v", got)
	}

	// At one touch time the symbol decides which trade is the 50th.
	tied := judged("AAAUSDT", records[SampleSize-1].ConfirmedAt, "-1")
	got = summarize(t, append(slices.Clone(records), tied))
	if got.Later != 1 || got.Losses != 1 {
		t.Errorf("tie at the 50th touch: %+v", got)
	}
}

// Acceptance 3.
func TestZoneIntervalByWeeks(t *testing.T) {
	records := judgedRecords(SampleSize, func(i int) string {
		return big.NewRat(int64(i%7-3), 10).FloatString(12)
	})
	want := summarize(t, records)
	if want.Interval == nil || want.Weeks != 8 || want.Interval.Low.Cmp(want.Interval.High) >= 0 {
		t.Fatalf("interval %+v over %d weeks", want.Interval, want.Weeks)
	}
	reversed := slices.Clone(records)
	slices.Reverse(reversed)
	rotated := append(slices.Clone(records[17:]), records[:17]...)
	for name, input := range map[string][]Record{"reversed": reversed, "rotated": rotated, "again": records} {
		if got := summarize(t, input); !sameInterval(got.Interval, want.Interval) {
			t.Errorf("%s: %+v, want %+v", name, got.Interval, want.Interval)
		}
	}

	// Every trade at one net R: every draw has that mean.
	got := summarize(t, judgedRecords(SampleSize, same("0.5")))
	if !sameInterval(got.Interval, &Interval{big.NewRat(1, 2), big.NewRat(1, 2)}) {
		t.Errorf("same net R: %+v", got.Interval)
	}

	// Two weeks of one trade each: draws are (a, a), (a, b), (b, b) with
	// probability 1/4, 1/2 and 1/4, so both tails are past 2.5%.
	two := []Record{
		judged("BTCUSDT", sampleStart, "-1"),
		judged("ETHUSDT", sampleStart.AddDate(0, 0, 7), "2"),
	}
	got = summarize(t, two)
	if got.Weeks != 2 || !sameInterval(got.Interval, &Interval{big.NewRat(-1, 1), big.NewRat(2, 1)}) {
		t.Errorf("two weeks: %d %+v", got.Weeks, got.Interval)
	}
	if mean := got.MeanNet.FloatString(2); mean != "0.50" {
		t.Errorf("mean %s", mean)
	}

	// Sunday 23:00 and Monday 00:00 UTC are two weeks; Monday and Sunday of one
	// week are one.
	monday := sampleStart.AddDate(0, 0, 7)
	split := []Record{judged("BTCUSDT", monday.Add(-time.Hour), "1"), judged("ETHUSDT", monday, "1")}
	if got := summarize(t, split); got.Weeks != 2 {
		t.Errorf("week boundary: %d weeks", got.Weeks)
	}
	one := []Record{judged("BTCUSDT", sampleStart, "1"), judged("ETHUSDT", monday.Add(-time.Hour), "-1")}
	if got := summarize(t, one); got.Weeks != 1 || got.Interval != nil || got.MeanNet == nil {
		t.Errorf("one week: %d %+v", got.Weeks, got.Interval)
	}
}

// A trade is placed by the earlier of its stored touch hour and the hour of its
// first fill: with an hour missing, the stored one is absent or later.
func TestZoneSampleOrderWithAMissingTouchHour(t *testing.T) {
	records := judgedRecords(SampleSize, same("0.5"))
	// Filled before every other trade was touched.
	filled := sampleStart.Add(-2 * time.Hour).Add(7 * time.Minute)
	for name, touched := range map[string]*time.Time{
		"no stored touch":    nil,
		"later stored touch": new(sampleStart.AddDate(0, 0, 200)),
	} {
		early := judged("ETHUSDT", sampleStart.Add(-4*time.Hour), "-9")
		early.Outcome.TouchOpen = touched
		early.Outcome.Executions = []Execution{
			{Kind: "fill", At: filled, Price: "105", Weight: "0.25", Reason: zonev1.ExecutionRung},
			{Kind: "exit", At: filled.Add(time.Hour), Price: "100", Weight: "0.25", Reason: zonev1.ExecutionStop},
		}
		got := summarize(t, append(slices.Clone(records), early))
		if got.Sample != SampleSize || got.Later != 1 || got.Losses != 1 {
			t.Errorf("%s: sample %d, later %d, losses %d", name, got.Sample, got.Later, got.Losses)
		}
	}
}

// Weeks of -0.7, 2.1, 2.1 and 2.1: three draws of the first and one of another
// have a mean of exactly zero, and the 2.5% point falls among them.
func TestZoneIntervalEndAtExactlyZero(t *testing.T) {
	var records []Record
	for week, c := range []struct {
		trades int
		net    string
	}{{14, "-0.050000000000"}, {12, "0.175000000000"}, {12, "0.175000000000"}, {12, "0.175000000000"}} {
		for i := range c.trades {
			records = append(records, judged("BTCUSDT", sampleStart.AddDate(0, 0, 7*week).Add(time.Duration(i)*time.Hour), c.net))
		}
	}
	got := summarize(t, records)
	if got.Sample != SampleSize || got.Weeks != 4 || got.Verdict != VerdictUnknown {
		t.Fatalf("sample %d over %d weeks: %q %+v", got.Sample, got.Weeks, got.Verdict, got.Interval)
	}
}

// Acceptance 4.
func TestZoneVerdict(t *testing.T) {
	for _, c := range []struct {
		name    string
		net     func(int) string
		verdict Verdict
		ok      func(Interval) bool
	}{
		{"above zero", func(i int) string { return []string{"0.8", "1.2"}[i%2] }, VerdictProfit,
			func(i Interval) bool { return i.Low.Sign() > 0 }},
		{"below zero", func(i int) string { return []string{"-0.8", "-1.2"}[i%2] }, VerdictLoss,
			func(i Interval) bool { return i.High.Sign() < 0 }},
		{"across zero", func(i int) string { return []string{"1", "-1"}[i/7%2] }, VerdictUnknown,
			func(i Interval) bool { return i.Low.Sign() < 0 && i.High.Sign() > 0 }},
		{"all zero", same("0"), VerdictUnknown,
			func(i Interval) bool { return i.Low.Sign() == 0 && i.High.Sign() == 0 }},
	} {
		got := summarize(t, judgedRecords(SampleSize, c.net))
		if got.Verdict != c.verdict || got.Interval == nil || !c.ok(*got.Interval) {
			t.Errorf("%s: %q %+v", c.name, got.Verdict, got.Interval)
		}
	}
	// Fifty trades in one week have no interval, so the sample says nothing.
	crowded := make([]Record, SampleSize)
	for i := range crowded {
		crowded[i] = judged("BTCUSDT", sampleStart.Add(time.Duration(i)*time.Hour), "1")
	}
	if got := summarize(t, crowded); got.Verdict != VerdictUnknown || got.Interval != nil {
		t.Errorf("one week: %q %+v", got.Verdict, got.Interval)
	}
}

// Acceptance 6.
func TestZoneStoppedRecord(t *testing.T) {
	now := sampleStart.Add(12 * time.Hour)
	for _, c := range []struct {
		through time.Time
		stopped bool
	}{
		{time.Time{}, true},
		{now.Add(-4 * time.Hour), true},
		{now.Add(-3 * time.Hour), false},
		{now.Add(-time.Hour), false},
	} {
		if got := Stopped(c.through, now); got != c.stopped {
			t.Errorf("%v: %v", now.Sub(c.through), got)
		}
	}
}
