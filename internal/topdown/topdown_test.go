package topdown

import (
	"testing"

	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

func TestCheckRefusesAnIncompleteTriggerBar(t *testing.T) {
	for name, trigger := range map[string]Bar{"unknown": {}, "partial": {Known: true, Partial: true}} {
		row := predictions.TopDownPracticeRow{}
		if got := Check(&row, Corners{}, nil, trigger, nil); got != "the trigger bar is missing or incomplete" {
			t.Errorf("%s: %q", name, got)
		}
	}
}
