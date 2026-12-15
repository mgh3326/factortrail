package chartseries

import "testing"

func TestDoubleLevelsUnequalExtremes(t *testing.T) {
	for _, tt := range []struct {
		name, first, neck, second, min, max, stop string
		top                                       bool
	}{
		{"bottom", "88", "99", "87", "105", "111", "2172/25", false},
		{"top", "112", "101", "113", "95", "89", "2828/25", true},
		{"bottom with higher right low", "87", "99", "88", "105", "111", "2197/25", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			levels, ok := DoubleLevels(patRat(tt.first), patRat(tt.neck), patRat(tt.second), tt.top)
			if !ok {
				t.Fatal("valid anchors rejected")
			}
			for name, got := range map[string]string{
				"height": levels.Height.RatString(), "minimum": levels.MinTarget.RatString(),
				"maximum": levels.MaxTarget.RatString(), "stop": levels.Stop.RatString(),
			} {
				want := map[string]string{"height": "12", "minimum": tt.min, "maximum": tt.max, "stop": tt.stop}[name]
				if got != want {
					t.Errorf("%s = %s, want %s", name, got, want)
				}
			}
		})
	}
}

func TestDoubleSwingShapeThresholds(t *testing.T) {
	for _, tt := range []struct {
		near, width int
		want        string
	}{
		{3, 15, DoubleAdam}, {3, 14, DoubleAmbiguous}, {4, 20, DoubleAmbiguous},
		{7, 20, DoubleEve}, {7, 21, DoubleAmbiguous}, {5, 10, DoubleAmbiguous},
		{0, 0, DoubleAmbiguous},
	} {
		if got := doubleSwingShape(tt.near, tt.width); got != tt.want {
			t.Errorf("doubleSwingShape(%d, %d) = %s, want %s", tt.near, tt.width, got, tt.want)
		}
	}
}
