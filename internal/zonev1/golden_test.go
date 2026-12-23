package zonev1

import (
	"compress/gzip"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"os"
	"reflect"
	"sort"
	"testing"
)

type goldenBox struct {
	FormedOpen        int64 `json:"formed_open"`
	Top, Bottom, Stop string
}

type goldenValues struct {
	Top, Mid, Bottom, Stop, Risk, T1 string
	Average                          string  `json:"planned_average"`
	StopPercent                      float64 `json:"stop_pct"`
	TouchOpen                        *int64  `json:"touch_open"`
	RR                               float64
	Eligible                         bool
	Exit                             string
	Deepest                          int
	GrossR                           float64 `json:"gross_R"`
	NetR                             float64 `json:"net_R"`
}

func TestGolden(t *testing.T) {
	f, err := os.Open("testdata/zone_v1_golden.json.gz")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	r, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	var data struct {
		Detection []struct {
			Symbol string
			Bars   [][]json.RawMessage
			Boxes  []goldenBox
		}
		Cases []struct {
			Kind, Symbol string
			FormedOpen   int64 `json:"formed_open"`
			ConfirmedAt  int64 `json:"confirmed_at"`
			Bars         [][]json.RawMessage
			Minutes      [][]string
			Want         goldenValues
		}
	}
	if err := json.NewDecoder(r).Decode(&data); err != nil {
		t.Fatal(err)
	}
	if len(data.Cases) != 24 || len(data.Detection) != 2 {
		t.Fatal("unexpected golden fixture size")
	}
	for _, sample := range data.Detection {
		t.Run("detect/"+sample.Symbol, func(t *testing.T) {
			hours := goldenHours(t, sample.Bars)
			// The fixture uses the first 60 hours as pivot history. Its
			// expected detections start after that warm-up.
			const warmup = 60
			zones := detect(t, hours)
			start := sort.Search(len(zones), func(i int) bool {
				return zones[i].Plan().FormedOpen >= hours[warmup].At
			})
			zones = zones[start:]
			if len(zones) != len(sample.Boxes) {
				t.Fatalf("got %d zones, want %d", len(zones), len(sample.Boxes))
			}
			for i, z := range zones {
				p, w := z.Plan(), sample.Boxes[i]
				if p.FormedOpen != w.FormedOpen {
					t.Errorf("zone %d formed at %d, want %d", i, p.FormedOpen, w.FormedOpen)
				}
				goldenPrice(t, "top", p.Top, w.Top)
				goldenPrice(t, "bottom", p.Bottom, w.Bottom)
				goldenPrice(t, "stop", p.Stop, w.Stop)
			}
		})
	}
	for i, c := range data.Cases {
		t.Run(fmt.Sprintf("%02d/%s/%s", i+1, c.Symbol, c.Kind), func(t *testing.T) {
			hours := goldenHours(t, c.Bars)
			var z Zone
			for _, candidate := range detect(t, hours) {
				if candidate.Plan().FormedOpen == c.FormedOpen {
					z = candidate
					break
				}
			}
			if z.formationHigh == nil {
				t.Fatal("formation not detected")
			}
			p, w := z.Plan(), c.Want
			if p.ConfirmedAt != c.ConfirmedAt {
				t.Fatalf("confirmed at %d, want %d", p.ConfirmedAt, c.ConfirmedAt)
			}
			goldenPrice(t, "top", p.Top, w.Top)
			goldenPrice(t, "mid", p.Mid, w.Mid)
			goldenPrice(t, "bottom", p.Bottom, w.Bottom)
			goldenPrice(t, "stop", p.Stop, w.Stop)
			goldenPrice(t, "average", p.Average, w.Average)
			goldenPrice(t, "risk", p.Risk, w.Risk)
			goldenNumber(t, "stop percent", p.StopPercent, w.StopPercent)

			tv := values(t, z, hours)
			if !reflect.DeepEqual(tv.TouchOpen, w.TouchOpen) {
				t.Errorf("first touch = %v, want %v", tv.TouchOpen, w.TouchOpen)
			}
			goldenPrice(t, "T1", tv.T1, w.T1)
			goldenNumber(t, "reward", tv.Reward, w.RR)
			if tv.Eligible != w.Eligible {
				t.Errorf("eligible = %v (%s), want %v", tv.Eligible, tv.Reason, w.Eligible)
			}

			minutes := make([]Bar, len(c.Minutes))
			for j, row := range c.Minutes {
				minutes[j] = candle(p.ConfirmedAt+int64(j)*minute, row...)
			}
			final := resolve(t, z, tv, minutes, p.ConfirmedAt+life)
			state, exit := Closed, w.Exit
			if exit == Unfilled {
				state, exit = Unfilled, ""
			}
			if final.State != state || final.Exit != exit || len(final.Fills) != w.Deepest {
				t.Errorf("outcome = %s/%s, %d fills, want %s/%s, %d fills", final.State, final.Exit, len(final.Fills), state, exit, w.Deepest)
			}
			goldenNumber(t, "gross R", final.GrossR, w.GrossR)
			goldenNumber(t, "net R", final.NetR, w.NetR)
			checkPrefixes(t, z, hours, minutes, final)
		})
	}
}

func checkPrefixes(t *testing.T, z Zone, hours, minutes []Bar, final Outcome) {
	t.Helper()
	p := z.Plan()
	cuts := []int{0, 1, 60, 240, 720, 1440, 2160, len(minutes)}
	for _, executions := range [][]Execution{final.Fills, final.Exits} {
		for _, e := range executions {
			cut := int((e.At-p.ConfirmedAt)/minute) + 1
			cuts = append(cuts, cut-1, cut)
		}
	}
	sort.Ints(cuts)
	var terminal *Outcome
	for _, cut := range cuts {
		asOf := p.ConfirmedAt + int64(cut)*minute
		end := sort.Search(len(hours), func(i int) bool { return hours[i].At+hour > asOf })
		got := resolve(t, z, values(t, z, hours[:end]), minutes[:cut], asOf)
		if terminal != nil && !reflect.DeepEqual(got, *terminal) {
			t.Fatalf("terminal outcome changed at minute cut %d", cut)
		}
		if got.State == Closed || got.State == Unfilled {
			terminal = &got
		}
		if cut == len(minutes) && !reflect.DeepEqual(got, final) {
			t.Fatal("prefix replay did not reach the golden-checked result")
		}
	}
}

func goldenHours(t *testing.T, rows [][]json.RawMessage) []Bar {
	t.Helper()
	bars := make([]Bar, 0, len(rows))
	for _, row := range rows {
		var at int64
		if err := json.Unmarshal(row[0], &at); err != nil {
			t.Fatal(err)
		}
		prices := make([]string, 4)
		for j := range prices {
			if err := json.Unmarshal(row[j+1], &prices[j]); err != nil {
				t.Fatal(err)
			}
		}
		// The fixture uses an all-NaN row to mark an absent hourly slot.
		if reflect.DeepEqual(prices, []string{"nan", "nan", "nan", "nan"}) {
			continue
		}
		bars = append(bars, candle(at, prices...))
	}
	return bars
}

func goldenPrice(t *testing.T, field string, got *big.Rat, want string) {
	t.Helper()
	w, _ := rat(want).Float64()
	goldenNumber(t, field, got, w)
}

func goldenNumber(t *testing.T, field string, got *big.Rat, want float64) {
	t.Helper()
	if got == nil {
		t.Errorf("%s missing, want %g", field, want)
		return
	}
	g, _ := got.Float64()
	if math.Abs(g-want) > 1e-9*math.Abs(want) {
		t.Errorf("%s = %.15g, want %.15g", field, g, want)
	}
}
