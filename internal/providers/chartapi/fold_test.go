package chartapi

import (
	"errors"
	"testing"
	"time"
)

func TestFold(t *testing.T) {
	open := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	bar := func(o, h, l, c string) Answer {
		return Answer{Outcome: Confirmed, Bar: Bucket{Open: o, High: h, Low: l, Close: c}}
	}
	none, lost := Answer{Outcome: NoTrade}, Answer{Outcome: Incomplete}
	failed := Answer{Err: ErrUnavailable}
	for _, tc := range []struct {
		name  string
		parts []Answer
		want  Outcome
		bar   Bucket
		err   error
	}{
		{"three parts", []Answer{bar("10", "12", "9.0", "11"), bar("11", "13.50", "10", "12"), bar("12", "13", "8", "9")}, Confirmed, Bucket{Open: "10", High: "13.50", Low: "8", Close: "9"}, nil},
		{"a part without a trade adds nothing", []Answer{none, bar("11", "13", "10", "12"), none}, Confirmed, Bucket{Open: "11", High: "13", Low: "10", Close: "12"}, nil},
		{"no part traded", []Answer{none, none, none}, NoTrade, Bucket{}, nil},
		{"an incomplete part", []Answer{none, lost, bar("1", "2", "1", "2")}, Incomplete, Bucket{}, nil},
		{"an absent part", []Answer{none, bar("1", "2", "1", "2")}, Incomplete, Bucket{}, nil},
		{"a low above its high", []Answer{bar("1", "2", "3", "2"), none, none}, Incomplete, Bucket{}, nil},
		{"a failed read", []Answer{none, failed, none}, Incomplete, Bucket{}, ErrUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			answers := map[time.Time]Answer{}
			for i, part := range tc.parts {
				answers[open.Add(time.Duration(i)*4*time.Hour)] = part
			}
			got := Fold(open, 12*time.Hour, 4*time.Hour, answers)
			if tc.want == Confirmed {
				tc.bar.OpenAt, tc.bar.CloseAt = open, open.Add(12*time.Hour)
			}
			if got.Outcome != tc.want || got.Bar != tc.bar || !errors.Is(got.Err, tc.err) {
				t.Errorf("Fold = %+v", got)
			}
		})
	}
}
