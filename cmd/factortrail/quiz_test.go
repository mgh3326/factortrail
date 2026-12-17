package main

import (
	"strings"
	"testing"

	"github.com/mgh3326/factortrail/internal/config"
)

// The quiz tools come with the predictions DSN on the retro profile, and only
// with it.
func TestQuizToolsFollowTheDSNSetting(t *testing.T) {
	names := []string{"quiz_question_save", "quiz_answer_record", "quiz_reveal", "quiz_grade_record", "quiz_list", "quiz_get"}
	without := listTools(t, nopEnv)
	with := listTools(t, envMap(config.EnvPredictionsPostgresDSN+"="+predictionsDSN))
	for _, name := range names {
		if strings.Contains(without, `"`+name+`"`) {
			t.Errorf("%s is listed without the DSN", name)
		}
		if !strings.Contains(with, `"`+name+`"`) {
			t.Errorf("%s is not listed with the DSN set", name)
		}
	}
}
