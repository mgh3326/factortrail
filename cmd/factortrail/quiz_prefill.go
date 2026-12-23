package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/mgh3326/factortrail/internal/config"
	"github.com/mgh3326/factortrail/internal/providers/chartapi"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
	"github.com/mgh3326/factortrail/internal/quizprefill"
)

const quizPrefillUsage = `사용법: factortrail quiz-prefill [--dry-run] [--resume 토큰] [--pause 5s] [--max-windows 200]

퀴즈 차트에 필요한 과거 봉을 채우고 JSON 한 줄을 출력합니다.
  --dry-run      저장된 봉만 조회하고 채움이 필요한 창을 셉니다.
  --resume       이전 결과의 next 값이 가리키는 창부터 진행합니다. --dry-run과 함께 쓸 수 없습니다.
  --pause        채움 요청 뒤 대기 시간입니다 (기본 5s, 1s~60s).
  --max-windows  채움을 요청할 최대 창 수입니다 (기본 200, 1~2000).

필수 설정: ` + config.EnvPredictionsPostgresDSN + `, ` + config.EnvChartAPIURL + `, ` + config.EnvChartAPIToken + `
종료 코드 0은 성공, 1은 실행 실패 또는 취소, 2는 사용법 또는 설정 오류입니다.
docs/quiz-prefill.md 참고.
`

type quizPrefillStore interface {
	quizprefill.Questions
	Close()
}

var (
	openQuizPrefillStore = func(ctx context.Context, dsn string) (quizPrefillStore, error) {
		return predictions.Open(ctx, dsn)
	}
	newQuizPrefillSource = func(url, token string) (chartapi.Source, error) {
		return chartapi.New(url, token)
	}
	quizPrefillWait = waitForQuizPrefill
)

func quizPrefill(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("quiz-prefill", flag.ContinueOnError)
	// Flag errors may echo supplied values. Print only the fixed usage text.
	flags.SetOutput(io.Discard)
	var opts quizprefill.Options
	flags.BoolVar(&opts.DryRun, "dry-run", false, "")
	flags.DurationVar(&opts.Pause, "pause", 5*time.Second, "")
	flags.IntVar(&opts.MaxWindows, "max-windows", 200, "")
	resume := false
	flags.Func("resume", "", func(token string) (err error) {
		resume = true
		opts.Resume, err = quizprefill.ParseToken(token)
		return err
	})
	err := flags.Parse(args)
	if errors.Is(err, flag.ErrHelp) {
		fmt.Fprint(stdout, quizPrefillUsage)
		return 0
	}
	if err != nil || flags.NArg() != 0 || opts.Pause < time.Second || opts.Pause > time.Minute ||
		opts.MaxWindows < 1 || opts.MaxWindows > 2000 || opts.DryRun && resume {
		fmt.Fprint(stderr, quizPrefillUsage)
		return 2
	}

	dsn := strings.TrimSpace(getenv(config.EnvPredictionsPostgresDSN))
	url := strings.TrimSpace(getenv(config.EnvChartAPIURL))
	token := strings.TrimSpace(getenv(config.EnvChartAPIToken))
	for _, setting := range []struct{ name, value string }{
		{config.EnvPredictionsPostgresDSN, dsn},
		{config.EnvChartAPIURL, url},
		{config.EnvChartAPIToken, token},
	} {
		if setting.value == "" {
			fmt.Fprintln(stderr, setting.name)
			return 2
		}
	}
	// The error names the rule, not the value; only the variable is printed.
	if predictions.ValidateDSN(dsn) != nil {
		fmt.Fprintln(stderr, config.EnvPredictionsPostgresDSN)
		return 2
	}
	source, err := newQuizPrefillSource(url, token)
	if err != nil {
		fmt.Fprintf(stderr, "factortrail quiz-prefill: %s 또는 %s 설정이 잘못되었습니다.\n", config.EnvChartAPIURL, config.EnvChartAPIToken)
		return 2
	}

	report := quizprefill.Report{DryRun: opts.DryRun, Next: opts.Resume.String(), Series: []quizprefill.SeriesReport{}}
	var runErr error
	if ctx.Err() == nil {
		store, err := openQuizPrefillStore(ctx, dsn)
		if err == nil {
			defer store.Close()
			runner := quizprefill.Runner{
				Questions: store, Source: source, Now: time.Now, Wait: quizPrefillWait,
				Progress: func(symbol string, interval chartapi.Interval) {
					fmt.Fprintf(stderr, "factortrail quiz-prefill: %s %s 창 채움 요청\n", symbol, interval)
				},
			}
			report, runErr = runner.Run(ctx, opts)
		} else {
			runErr = err
		}
	}
	if ctx.Err() != nil {
		report.Stopped = "cancelled"
	}
	if err := json.NewEncoder(stdout).Encode(report); err != nil {
		fmt.Fprintln(stderr, "factortrail quiz-prefill: 결과를 출력하지 못했습니다.")
		return 1
	}
	if runErr != nil && report.Stopped != "cancelled" {
		fmt.Fprintln(stderr, "factortrail quiz-prefill: 데이터베이스에서 퀴즈 문항을 읽지 못했습니다.")
	}
	if runErr != nil || report.Failed() {
		return 1
	}
	return 0
}

func waitForQuizPrefill(ctx context.Context, pause time.Duration) error {
	timer := time.NewTimer(pause)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
