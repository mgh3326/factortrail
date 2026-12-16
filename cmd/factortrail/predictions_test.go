package main

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"

	"github.com/mgh3326/factortrail/internal/config"
)

// A DSN with a password that must never reach stderr or a log line. The host
// is unroutable on purpose: nothing here connects.
const predictionsDSN = "postgres://owner:s3cr3t-pw@127.0.0.1:1/factortrail_db?sslmode=disable"

func TestMigrateRefusalsAreExitCode2AndNeverEchoTheDSN(t *testing.T) {
	for name, tc := range map[string]struct {
		args []string
		env  func(string) string
	}{
		"unset":      {[]string{"migrate"}, nopEnv},
		"bad scheme": {[]string{"migrate"}, envMap(config.EnvPredictionsPostgresDSN + "=mysql://u:s3cr3t-pw@h/d")},
		"query":      {[]string{"migrate"}, envMap(config.EnvPredictionsPostgresDSN + "=postgres://u:s3cr3t-pw@h/d?host=other")},
		"argument":   {[]string{"migrate", predictionsDSN}, envMap(config.EnvPredictionsPostgresDSN + "=" + predictionsDSN)},
	} {
		var out, errb bytes.Buffer
		if code := run(context.Background(), tc.args, tc.env, &out, &errb, nil); code != 2 {
			t.Errorf("%s: exit code = %d, want 2 (stderr %q)", name, code, errb.String())
		}
		if strings.Contains(errb.String()+out.String(), "s3cr3t-pw") {
			t.Errorf("%s: the password was printed", name)
		}
	}
}

func TestMigrateHelpAndUsage(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run(context.Background(), []string{"migrate", "-h"}, nopEnv, &out, &errb, nil); code != 0 || !strings.Contains(out.String(), config.EnvPredictionsPostgresDSN) {
		t.Errorf("help: code %d out %q", code, out.String())
	}
	out.Reset()
	if code := run(context.Background(), nil, nopEnv, &out, &errb, nil); code != 2 || !strings.Contains(errb.String(), "migrate") {
		t.Errorf("usage lacks migrate: %q", errb.String())
	}
}

// A real database failure is exit code 1 and the DSN is still not printed.
func TestMigrateDatabaseFailureIsExitCode1(t *testing.T) {
	var out, errb bytes.Buffer
	code := run(context.Background(), []string{"migrate"}, envMap(config.EnvPredictionsPostgresDSN+"="+predictionsDSN), &out, &errb, nil)
	if code != 1 {
		t.Fatalf("exit code = %d, want 1 (stderr %q)", code, errb.String())
	}
	if strings.Contains(errb.String()+out.String(), "s3cr3t-pw") {
		t.Error("the password was printed")
	}
}

// listTools serves a dev retro process and returns the body of tools/list.
func listTools(t *testing.T, env func(string) string) string {
	t.Helper()
	lnCh := make(chan net.Listener, 1)
	listen := func(addr string) (net.Listener, error) {
		ln, err := net.Listen("tcp", addr)
		lnCh <- ln
		return ln, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int, 1)
	var out, errb bytes.Buffer
	go func() {
		done <- run(ctx, []string{"serve", "--dev", "--profile", "retro", "--addr", "127.0.0.1:0"}, env, &out, &errb, listen)
	}()
	ln := <-lnCh
	req, _ := http.NewRequest(http.MethodPost, "http://"+ln.Addr().String()+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	cancel()
	if code := <-done; code != 0 {
		t.Fatalf("exit code = %d stderr = %q", code, errb.String())
	}
	if strings.Contains(out.String()+errb.String(), "s3cr3t-pw") {
		t.Error("the password reached the logs")
	}
	return string(body)
}

func TestPredictionToolsFollowTheDSNSetting(t *testing.T) {
	if got := listTools(t, nopEnv); strings.Contains(got, "chart_") || strings.Contains(got, "trade_plan") {
		t.Errorf("prediction tools listed without the DSN: %s", got)
	}
	got := listTools(t, envMap(config.EnvPredictionsPostgresDSN+"="+predictionsDSN))
	for _, name := range []string{"chart_prediction_record", "chart_prediction_list", "chart_prediction_scores", "chart_bars_until", "trade_plan_record", "trade_plan_list", "trade_plan_scores"} {
		if !strings.Contains(got, `"`+name+`"`) {
			t.Errorf("%s is not listed with the DSN set", name)
		}
	}
	for _, name := range []string{"chart_line_save", "chart_line_list", "chart_line_retire"} {
		if !strings.Contains(got, `"`+name+`"`) {
			t.Errorf("%s is not listed with the DSN set", name)
		}
	}
}

func TestServeRefusesAnInvalidPredictionsDSN(t *testing.T) {
	var out, errb bytes.Buffer
	env := envMap(config.EnvPredictionsPostgresDSN + "=postgres://owner:s3cr3t-pw@h/d?options=-c%20search_path%3Dpublic")
	code := run(context.Background(), []string{"serve", "--dev", "--profile", "retro", "--addr", "127.0.0.1:0"}, env, &out, &errb, nil)
	if code != 2 || strings.Contains(errb.String(), "s3cr3t-pw") {
		t.Errorf("exit code %d, stderr %q", code, errb.String())
	}
}

func TestCriterionToolsFollowTheDSNSetting(t *testing.T) {
	if got := listTools(t, nopEnv); strings.Contains(got, "criterion_") {
		t.Fatalf("criteria tools listed without the DSN: %s", got)
	}
	got := listTools(t, envMap(config.EnvPredictionsPostgresDSN+"="+predictionsDSN))
	for _, name := range []string{"criterion_save", "criterion_get", "criterion_list", "criterion_set_state"} {
		if !strings.Contains(got, `"`+name+`"`) {
			t.Errorf("%s is not listed with the DSN set", name)
		}
	}
}
