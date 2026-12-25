package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/config"
	"github.com/mgh3326/factortrail/internal/providers/chartapi"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
	"github.com/mgh3326/factortrail/internal/quizprefill"
)

const (
	prefillDSN      = "postgresql://serve:fake-quiz-credential@localhost/factortrail"
	prefillToken    = "fake-quiz-chart-token"
	prefillUpstream = "private upstream response"
	prefillAuthor   = "private quiz author"
	prefillPrompt   = "private quiz prompt"
	prefillPrice    = "7234567.12345"
	prefillKey      = "private answer key"
	prefillResume   = "UPBIT:BTCKRW/1m/2026-05-30T00:00:00Z"
)

func prefillEnv(name string) string {
	return map[string]string{
		config.EnvPredictionsPostgresDSN: prefillDSN,
		config.EnvChartAPIURL:            "http://localhost:8793",
		config.EnvChartAPIToken:          prefillToken,
	}[name]
}

type prefillStore struct {
	listErr error
	closed  bool
}

func (s *prefillStore) Close() { s.closed = true }

func (s *prefillStore) ListQuizQuestions(_ context.Context, filter predictions.QuizFilter) ([]predictions.QuizSummary, error) {
	if filter.Limit != predictions.MaxListLimit {
		return nil, errors.New("wrong list limit")
	}
	return []predictions.QuizSummary{{ID: 93, Prompt: prefillPrompt, Author: prefillAuthor}}, s.listErr
}

func (s *prefillStore) QuizQuestionByID(context.Context, int64) (predictions.QuizDetail, error) {
	at := time.Date(2026, 6, 2, 0, 0, 0, 0, time.UTC)
	return predictions.QuizDetail{
		Question: predictions.QuizQuestionRow{ID: 93, TF: "15m", Symbol: "UPBIT:BTCKRW", CutoffAt: at,
			Author: prefillAuthor, Prompt: prefillPrompt},
		RevealedAt: &at,
		Items: []predictions.QuizItemRow{{Kind: predictions.QuizFree,
			Evidence:  json.RawMessage(`{"anchors":[{"bar_open_at":"2026-06-01T00:00:00Z","price":"` + prefillPrice + `"}]}`),
			AnswerKey: json.RawMessage(`{"text":"` + prefillKey + `"}`),
		}},
	}, nil
}

type prefillSource func(context.Context, chartapi.Query) (chartapi.Response, error)

func (f prefillSource) Bars(ctx context.Context, q chartapi.Query) (chartapi.Response, error) {
	return f(ctx, q)
}

func requirePrefillSanitized(t *testing.T, outputs string) {
	t.Helper()
	for _, value := range []string{prefillDSN, "fake-quiz-credential", prefillToken, prefillUpstream, prefillAuthor, prefillPrompt, prefillPrice, prefillKey} {
		if strings.Contains(outputs, value) {
			t.Error("private text was printed")
		}
	}
}

func TestQuizPrefillCommandReportsAndExits(t *testing.T) {
	open, source, wait := openQuizPrefillStore, newQuizPrefillSource, quizPrefillWait
	t.Cleanup(func() { openQuizPrefillStore, newQuizPrefillSource, quizPrefillWait = open, source, wait })
	for _, tc := range []struct {
		name     string
		args     []string
		exit     int
		stopped  string
		failures int
		progress int
	}{
		{"max windows", []string{"--max-windows", "1", "--pause", "1s"}, 0, "max_windows", 0, 1},
		{"resumed", []string{"--max-windows", "1", "--resume", prefillResume}, 0, "max_windows", 0, 1},
		{"cancelled before open", []string{"--resume", prefillResume}, 1, "cancelled", 0, 0},
		{"dry run", []string{"--dry-run"}, 0, "", 0, 0},
		{"chart failure", nil, 1, "failures", 3, 3},
		{"open failure", nil, 1, "", 0, 0},
		{"list failure", nil, 1, "", 0, 0},
		{"cancelled", nil, 1, "cancelled", 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.name == "cancelled before open" {
				cancel()
			}
			secretErr := errors.New(prefillUpstream + " " + prefillDSN + " " + prefillToken)
			store := &prefillStore{}
			opened := false
			openQuizPrefillStore = func(_ context.Context, dsn string) (quizPrefillStore, error) {
				if dsn != prefillDSN {
					t.Error("wrong database setting")
				}
				if tc.name == "open failure" {
					return nil, secretErr
				}
				opened = true
				return store, nil
			}
			if tc.name == "list failure" {
				store.listErr = secretErr
			}
			quizPrefillWait = func(ctx context.Context, pause time.Duration) error {
				if tc.name == "max windows" && pause != time.Second {
					t.Errorf("pause = %s, want 1s", pause)
				}
				return ctx.Err()
			}
			requests := 0
			newQuizPrefillSource = func(url, token string) (chartapi.Source, error) {
				if url != prefillEnv(config.EnvChartAPIURL) || token != prefillToken {
					t.Error("wrong chart settings")
				}
				return prefillSource(func(_ context.Context, q chartapi.Query) (chartapi.Response, error) {
					requests++
					if tc.name == "cancelled" {
						cancel()
					}
					if tc.name == "resumed" && q.From.Format(time.RFC3339) > "2026-05-30T00:00:00Z" {
						t.Error("asked for a window before the resume token")
					}
					if !q.NoFill {
						if tc.name == "dry run" {
							t.Error("dry run filled a window")
						}
						if tc.name == "chart failure" {
							return chartapi.Response{}, secretErr
						}
						return chartapi.Response{Fill: chartapi.FillOK, WriteMode: "write", Inserted: 1}, nil
					}
					return chartapi.Response{Fill: chartapi.FillSkipped, WriteMode: "write"}, nil
				}), nil
			}
			var out, stderr bytes.Buffer
			code := run(ctx, append([]string{"quiz-prefill"}, tc.args...), prefillEnv, &out, &stderr, nil)
			requirePrefillSanitized(t, out.String()+stderr.String())
			if code != tc.exit || strings.Count(out.String(), "\n") != 1 || strings.Count(stderr.String(), "창 채움 요청") != tc.progress {
				t.Fatalf("exit = %d; stdout = %q; stderr = %q", code, &out, &stderr)
			}
			var r quizprefill.Report
			if err := json.Unmarshal(out.Bytes(), &r); err != nil || r.Stopped != tc.stopped || r.Series == nil {
				t.Fatalf("report = %+v, error = %v", r, err)
			}
			if opened && !store.closed {
				t.Error("store was not closed")
			}
			// The stored chart source keeps every window unstored, so a bounded
			// run names the next one; a run that reached nothing keeps the token.
			switch tc.name {
			case "max windows", "resumed":
				next, err := quizprefill.ParseToken(r.Next)
				if err != nil || !strings.Contains(out.String(), `"next":"UPBIT:BTCKRW/1m/`) {
					t.Fatalf("next = %q", r.Next)
				}
				if tc.name == "resumed" && (r.Series[0].Skipped == 0 || next.From.Format(time.RFC3339) >= "2026-05-30T00:00:00Z") {
					t.Fatalf("resumed = %+v", r)
				}
			case "cancelled before open", "open failure", "list failure", "dry run", "cancelled":
				want := ""
				if tc.name == "cancelled before open" {
					want = prefillResume
				}
				if tc.name == "cancelled" {
					want = r.Next // the window being worked on
					if _, err := quizprefill.ParseToken(want); err != nil {
						t.Fatalf("next = %q", want)
					}
				}
				if r.Next != want || !strings.Contains(out.String(), `"next":`) {
					t.Fatalf("next = %q, want %q", r.Next, want)
				}
			}
			for _, s := range r.Series {
				count, toFill := s.Stored+s.Filled+s.Unfinished+s.Failed+s.Skipped+s.NotReached, 0
				if s.ToFill != nil {
					toFill = *s.ToFill
				}
				if count+toFill != s.Windows || s.Failed != tc.failures {
					t.Fatalf("series = %+v", s)
				}
			}
			if tc.name == "dry run" {
				if len(r.Series) != 1 || !r.DryRun || r.Series[0].ToFill == nil || *r.Series[0].ToFill != requests || requests != r.Series[0].Windows {
					t.Fatalf("dry run = %+v, calls = %d", r, requests)
				}
			} else if strings.Contains(out.String(), "to_fill") {
				t.Error("to_fill appeared outside dry run")
			}
			if tc.name == "max windows" && (requests != 3 || len(r.Series) != 1 || r.Series[0].Filled != 1) {
				t.Fatalf("limited run = %+v, calls = %d", r, requests)
			}
			if tc.name == "cancelled" && requests != 1 {
				t.Errorf("requests at cancellation = %d", requests)
			}
		})
	}
}

func TestQuizPrefillCommandRefusesBadUsageAndSettings(t *testing.T) {
	for _, missing := range []string{config.EnvPredictionsPostgresDSN, config.EnvChartAPIURL, config.EnvChartAPIToken} {
		var out, stderr bytes.Buffer
		code := run(context.Background(), []string{"quiz-prefill"}, func(key string) string {
			if key == missing {
				return " "
			}
			return prefillEnv(key)
		}, &out, &stderr, nil)
		if code != 2 || out.Len() != 0 || stderr.String() != missing+"\n" {
			t.Fatalf("missing %s: exit = %d; stdout = %q; stderr = %q", missing, code, &out, &stderr)
		}
	}
	for _, args := range [][]string{
		{"--pause", "999ms"}, {"--pause", "61s"}, {"--pause", prefillToken},
		{"--max-windows", "0"}, {"--max-windows", "2001"}, {"--max-windows"},
		{"--unknown=" + prefillDSN}, {prefillDSN},
		{"--resume"}, {"--resume", ""}, {"--resume", "UPBIT:BTCKRW"}, {"--resume", prefillDSN},
		{"--dry-run", "--resume", prefillResume}, {"--resume=" + prefillResume, "--dry-run"},
	} {
		var out, stderr bytes.Buffer
		code := run(context.Background(), append([]string{"quiz-prefill"}, args...), prefillEnv, &out, &stderr, nil)
		requirePrefillSanitized(t, out.String()+stderr.String())
		if code != 2 || out.Len() != 0 || stderr.String() != quizPrefillUsage {
			t.Fatalf("invalid usage: exit = %d, stdout = %q, stderr = %q", code, &out, &stderr)
		}
	}
	var out, stderr bytes.Buffer
	code := run(context.Background(), []string{"quiz-prefill", "--help"}, func(string) string {
		t.Error("help read settings")
		return ""
	}, &out, &stderr, nil)
	if code != 0 || !strings.Contains(out.String(), "--dry-run") || stderr.Len() != 0 {
		t.Fatalf("help: exit = %d; stdout = %q; stderr = %q", code, &out, &stderr)
	}
}

// Runtime database failures stay exit 1: the open and list failure rows of
// TestQuizPrefillCommandReportsAndExits.
func TestQuizPrefillCommandRefusesAnInvalidDatabaseSettingBeforeOpening(t *testing.T) {
	open, source, wait := openQuizPrefillStore, newQuizPrefillSource, quizPrefillWait
	t.Cleanup(func() { openQuizPrefillStore, newQuizPrefillSource, quizPrefillWait = open, source, wait })
	// A value that got past the check would otherwise sit in the retry pauses.
	quizPrefillWait = func(context.Context, time.Duration) error { return nil }
	openQuizPrefillStore = func(context.Context, string) (quizPrefillStore, error) {
		t.Error("opened the database")
		return &prefillStore{}, nil
	}
	newQuizPrefillSource = func(string, string) (chartapi.Source, error) {
		t.Error("made a chart source")
		return prefillSource(func(context.Context, chartapi.Query) (chartapi.Response, error) {
			return chartapi.Response{}, errors.New("not expected")
		}), nil
	}
	for _, bad := range []string{
		"fake-quiz-credential",
		"host=localhost user=serve password=fake-quiz-credential",
		"mysql://serve:fake-quiz-credential@localhost/factortrail",
		"postgresql://localhost/factortrail",
		"postgresql://serve:fake-quiz-credential@localhost",
		"postgresql://serve:fake-quiz-credential@localhost:port/factortrail",
		"postgresql://serve:fake-quiz-credential@localhost/factortrail?options=x",
		"postgresql://serve:fake-quiz-credential@localhost/factortrail?sslmode=unknown",
	} {
		var out, stderr bytes.Buffer
		code := run(context.Background(), []string{"quiz-prefill"}, func(key string) string {
			if key == config.EnvPredictionsPostgresDSN {
				return bad
			}
			return prefillEnv(key)
		}, &out, &stderr, nil)
		if code != 2 || out.Len() != 0 || stderr.String() != config.EnvPredictionsPostgresDSN+"\n" {
			t.Errorf("%q: exit = %d; stdout = %q; stderr = %q", bad, code, &out, &stderr)
		}
	}
}
