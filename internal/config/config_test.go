package config

import (
	"errors"
	"flag"
	"strings"
	"testing"
)

func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

var fullAccess = map[string]string{
	EnvAccessTeamDomain:    "example-team.cloudflareaccess.com",
	EnvAccessAUD:           "aud-tag",
	EnvAccessAllowedEmails: "operator@example.com, second@example.com",
}

func with(base map[string]string, kv ...string) map[string]string {
	out := map[string]string{}
	for k, v := range base {
		out[k] = v
	}
	for i := 0; i < len(kv); i += 2 {
		out[kv[i]] = kv[i+1]
	}
	return out
}

func TestLoadProduction(t *testing.T) {
	cfg, err := Load([]string{"--profile", "retro"}, env(fullAccess))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Profile != "retro" || cfg.Dev {
		t.Fatalf("cfg = %+v", cfg)
	}
	if cfg.Addr != DefaultAddr {
		t.Fatalf("addr = %q, want the loopback default %q", cfg.Addr, DefaultAddr)
	}
	if !strings.HasPrefix(DefaultAddr, "127.0.0.1:") {
		t.Fatalf("default address %q is not loopback", DefaultAddr)
	}
	if got := cfg.Access.AllowedEmails; len(got) != 2 || got[0] != "operator@example.com" || got[1] != "second@example.com" {
		t.Fatalf("emails = %q", got)
	}
}

func TestEnvSuppliesProfileAndAddress(t *testing.T) {
	cfg, err := Load(nil, env(with(fullAccess, EnvProfile, " retro\n", EnvAddr, "0.0.0.0:9000", EnvPublicHost, "tools.example.com")))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Profile != "retro" || cfg.Addr != "0.0.0.0:9000" || cfg.PublicHost != "tools.example.com" {
		t.Fatalf("cfg = %+v", cfg)
	}
}

func TestFlagsOverrideEnv(t *testing.T) {
	cfg, err := Load([]string{"--profile", "retro", "--addr", "127.0.0.1:9100", "--public-host", "b.example.com"},
		env(with(fullAccess, EnvProfile, "other", EnvAddr, "127.0.0.1:9000", EnvPublicHost, "a.example.com")))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Profile != "retro" || cfg.Addr != "127.0.0.1:9100" || cfg.PublicHost != "b.example.com" {
		t.Fatalf("cfg = %+v", cfg)
	}
}

func TestProductionRequiresAllThreeAccessSettings(t *testing.T) {
	all := []string{EnvAccessTeamDomain, EnvAccessAUD, EnvAccessAllowedEmails}
	// Every proper subset of the three settings, including none, is refused.
	for mask := 0; mask < 7; mask++ {
		m := map[string]string{}
		for i, k := range all {
			if mask&(1<<i) != 0 {
				m[k] = fullAccess[k]
			}
		}
		_, err := Load([]string{"--profile", "retro"}, env(m))
		if err == nil {
			t.Errorf("mask %03b: production start accepted an incomplete Access configuration", mask)
			continue
		}
		for i, k := range all {
			if mask&(1<<i) == 0 && !strings.Contains(err.Error(), k) {
				t.Errorf("mask %03b: error %q does not name the missing %s", mask, err, k)
			}
		}
	}
}

func TestBlankAccessValuesCountAsUnset(t *testing.T) {
	m := with(fullAccess, EnvAccessAUD, "   ", EnvAccessAllowedEmails, " , ,")
	_, err := Load([]string{"--profile", "retro"}, env(m))
	if err == nil || !strings.Contains(err.Error(), EnvAccessAUD) || !strings.Contains(err.Error(), EnvAccessAllowedEmails) {
		t.Fatalf("err = %v, want both blank settings named", err)
	}
}

func TestErrorsDoNotEchoValues(t *testing.T) {
	m := map[string]string{EnvAccessTeamDomain: "secret-team.example.com", EnvAccessAUD: "secret-aud"}
	_, err := Load([]string{"--profile", "retro"}, env(m))
	if err == nil {
		t.Fatal("expected an error")
	}
	if strings.Contains(err.Error(), "secret-team") || strings.Contains(err.Error(), "secret-aud") {
		t.Fatalf("error leaks a configured value: %v", err)
	}
}

func TestDevModeLoopbackOnly(t *testing.T) {
	tests := []struct {
		addr string
		ok   bool
	}{
		{"127.0.0.1:8820", true},
		{"127.0.0.1:0", true},
		{"[::1]:8820", true},
		{"localhost:8820", true},
		{"127.5.5.5:8820", true},
		{"0.0.0.0:8820", false},
		{":8820", false},
		{"[::]:8820", false},
		{"192.168.1.10:8820", false},
		{"10.0.0.1:8820", false},
		{"example.com:8820", false},
		{"localhost.example.com:8820", false},
		{"127.0.0.1", false},
		{"127.0.0.1:notaport", false},
		{"127.0.0.1:70000", false},
		{"", true}, // empty means the loopback default
	}
	for _, tt := range tests {
		t.Run(tt.addr, func(t *testing.T) {
			args := []string{"--dev", "--profile", "retro"}
			if tt.addr != "" {
				args = append(args, "--addr", tt.addr)
			}
			_, err := Load(args, env(nil))
			if (err == nil) != tt.ok {
				t.Fatalf("dev addr %q: err = %v, want ok=%v", tt.addr, err, tt.ok)
			}
			if err != nil && !strings.Contains(err.Error(), "loopback") && !strings.Contains(err.Error(), "address") {
				t.Fatalf("error %q does not say what is wrong with the address", err)
			}
		})
	}
}

func TestDevModeAcceptsNoAccessButNotAPartialSet(t *testing.T) {
	if _, err := Load([]string{"--dev", "--profile", "retro"}, env(nil)); err != nil {
		t.Fatalf("dev without Access refused: %v", err)
	}
	cfg, err := Load([]string{"--dev", "--profile", "retro"}, env(fullAccess))
	if err != nil || !cfg.Access.Configured() {
		t.Fatalf("dev with full Access: cfg = %+v err = %v", cfg, err)
	}
	if _, err := Load([]string{"--dev", "--profile", "retro"}, env(map[string]string{EnvAccessAUD: "x"})); err == nil {
		t.Fatal("dev accepted a partial Access configuration")
	}
}

func TestDevIsFlagOnly(t *testing.T) {
	cfg, err := Load([]string{"--profile", "retro"}, env(with(fullAccess, "FACTORTRAIL_DEV", "1")))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Dev {
		t.Fatal("dev mode switched on by the environment")
	}
}

func TestLoadRejectsBadArguments(t *testing.T) {
	if _, err := Load([]string{"--nope"}, env(fullAccess)); err == nil {
		t.Fatal("unknown flag accepted")
	}
	if _, err := Load([]string{"--profile", "retro", "extra"}, env(fullAccess)); err == nil {
		t.Fatal("positional argument accepted")
	}
	if _, err := Load([]string{"-h"}, env(fullAccess)); !errors.Is(err, flag.ErrHelp) {
		t.Fatalf("-h err = %v, want flag.ErrHelp", err)
	}
}

func TestProfileIsPassedThroughUnvalidated(t *testing.T) {
	// Profile names are owned by the profile table in internal/mcp; config
	// only trims. An empty name reaches that table and is refused there.
	cfg, err := Load(nil, env(fullAccess))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Profile != "" {
		t.Fatalf("profile = %q, want empty", cfg.Profile)
	}
}

func TestAutoTraderReadModeDefaultsFromBoardPoolAndAllowsHTTPRollback(t *testing.T) {
	cfg, err := Load([]string{"--profile", "retro"}, env(fullAccess))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AutoTraderReads != "http" {
		t.Fatalf("mode without board PostgreSQL = %q, want http", cfg.AutoTraderReads)
	}
	boardDSN := with(fullAccess,
		EnvBoardPostgresDSN, "postgres://reader:synthetic@db.example.test/board",
		EnvBoardRedisDSN, "redis://127.0.0.1/0", EnvBoardStreamPrefix, "ft:", EnvBoardKeyPrefix, "ft:")
	cfg, err = Load([]string{"--profile", BoardProfile}, env(boardDSN))
	if err != nil || cfg.AutoTraderReads != "db" || cfg.BoardData.PostgresDSN != "postgres://reader:synthetic@db.example.test/board" {
		t.Fatalf("mode/board pool = %q/%q, err=%v", cfg.AutoTraderReads, cfg.BoardData.PostgresDSN, err)
	}
	cfg, err = Load([]string{"--profile", "retro"}, env(with(fullAccess, EnvAutoTraderReads, "http")))
	if err != nil || cfg.AutoTraderReads != "http" {
		t.Fatalf("HTTP rollback mode = %q, err=%v", cfg.AutoTraderReads, err)
	}
	if _, err = Load([]string{"--profile", "retro"}, env(with(fullAccess, EnvAutoTraderReads, "other"))); err == nil {
		t.Fatal("accepted unknown mode")
	}
}

func TestUpstreamSettingsGoTogether(t *testing.T) {
	both := with(fullAccess, EnvRetroBaseURL, "http://127.0.0.1:8000", EnvRetroTokenFile, "/run/secrets/retro-token")
	cfg, err := Load([]string{"--profile", "retro"}, env(both))
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Upstream.Configured() || cfg.Upstream.BaseURL != "http://127.0.0.1:8000" || cfg.Upstream.TokenFile != "/run/secrets/retro-token" {
		t.Fatalf("upstream = %+v", cfg.Upstream)
	}

	cfg, err = Load([]string{"--profile", "retro"}, env(fullAccess))
	if err != nil {
		t.Fatalf("neither upstream setting must be accepted: %v", err)
	}
	if cfg.Upstream.Configured() {
		t.Fatalf("upstream = %+v, want unconfigured", cfg.Upstream)
	}
}

func TestBoardUpstreamSettingsGoTogether(t *testing.T) {
	both := with(fullAccess, EnvRetroBaseURL, "http://127.0.0.1:8000", EnvRetroTokenFile, "/run/secrets/retro-token")
	cfg, err := Load([]string{"--profile", BoardProfile}, env(both))
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Upstream.Configured() || cfg.Upstream.BaseURL != "http://127.0.0.1:8000" || cfg.Upstream.TokenFile != "/run/secrets/retro-token" {
		t.Fatalf("board upstream = %+v", cfg.Upstream)
	}

	cfg, err = Load([]string{"--profile", BoardProfile}, env(fullAccess))
	if err != nil {
		t.Fatalf("board neither upstream setting must be accepted: %v", err)
	}
	if cfg.Upstream.Configured() {
		t.Fatalf("board upstream = %+v, want unconfigured", cfg.Upstream)
	}

	for name, m := range map[string]map[string]string{
		"base URL without token file": with(fullAccess, EnvRetroBaseURL, "http://127.0.0.1:8000"),
		"token file without base URL": with(fullAccess, EnvRetroTokenFile, "/run/secrets/retro-token"),
		"blank token file":            with(fullAccess, EnvRetroBaseURL, "http://127.0.0.1:8000", EnvRetroTokenFile, "  "),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Load([]string{"--profile", BoardProfile}, env(m))
			if err == nil {
				t.Fatalf("board partial upstream configuration was accepted")
			}
			msg := err.Error()
			if !strings.Contains(msg, EnvRetroBaseURL) || !strings.Contains(msg, EnvRetroTokenFile) {
				t.Fatalf("error %q does not name both settings", msg)
			}
		})
	}
}

func TestPartialUpstreamIsRefusedNamingSettingsOnly(t *testing.T) {
	const baseSecret, fileSecret = "http://secret-host.example:8000", "/secret/path/token"
	for name, m := range map[string]map[string]string{
		"base URL without token file": with(fullAccess, EnvRetroBaseURL, baseSecret),
		"token file without base URL": with(fullAccess, EnvRetroTokenFile, fileSecret),
		"blank token file":            with(fullAccess, EnvRetroBaseURL, baseSecret, EnvRetroTokenFile, "  "),
	} {
		t.Run(name, func(t *testing.T) {
			for _, args := range [][]string{{"--profile", "retro"}, {"--profile", "retro", "--dev"}} {
				_, err := Load(args, env(m))
				if err == nil {
					t.Fatalf("args %v: partial upstream configuration was accepted", args)
				}
				msg := err.Error()
				if !strings.Contains(msg, EnvRetroBaseURL) || !strings.Contains(msg, EnvRetroTokenFile) {
					t.Fatalf("error %q does not name both settings", msg)
				}
				if strings.Contains(msg, "secret") {
					t.Fatalf("error leaks a configured value: %q", msg)
				}
			}
		})
	}
}

func TestBoardDataSettingsAreAllOrNoneAndBoardOnly(t *testing.T) {
	settings := []string{
		EnvBoardPostgresDSN, "postgres://reader:synthetic@db.example.test/board",
		EnvBoardRedisDSN, "redis://cache.example.test",
		EnvBoardStreamPrefix, "streams:",
		EnvBoardKeyPrefix, "keys:",
	}
	board := []string{"--profile", BoardProfile}
	for i := 0; i < len(settings); i += 2 {
		input := with(fullAccess, settings...)
		delete(input, settings[i])
		if _, err := Load(board, env(input)); err == nil || !strings.Contains(err.Error(), settings[i]) ||
			strings.Contains(err.Error(), "synthetic") {
			t.Fatalf("partial settings missing %s were not refused safely", settings[i])
		}
	}
	input := with(fullAccess, settings...)
	if cfg, err := Load(board, env(input)); err != nil || !cfg.BoardData.Configured() {
		t.Fatal("board did not load complete direct reader settings")
	}
	if cfg, err := Load(board, env(fullAccess)); err != nil || cfg.BoardData.Configured() {
		t.Fatal("direct readers must be optional")
	}
	input[EnvStoredChartPostgresDSN] = "postgres://reader:synthetic@db.example.test/chart"
	retroOnly := func(name string) string {
		for i := 0; i < len(settings); i += 2 {
			// Retro reuses only the shared PostgreSQL pool for mock retro reads;
			// Redis, stream and key prefixes stay board-only.
			if name == settings[i] && name != EnvBoardPostgresDSN {
				t.Errorf("retro looked up board setting %s", name)
			}
		}
		return input[name]
	}
	if cfg, err := Load([]string{"--profile", "retro"}, retroOnly); err != nil ||
		cfg.BoardData.Configured() || cfg.BoardData.PostgresDSN != "postgres://reader:synthetic@db.example.test/board" ||
		cfg.StoredChartDSN != "postgres://reader:synthetic@db.example.test/chart" {
		t.Fatalf("retro shared Postgres DSN = %q stored chart = %q, err=%v", cfg.BoardData.PostgresDSN, cfg.StoredChartDSN, err)
	}
}

func TestStrategySettingsGoTogetherAndOnlyForBoard(t *testing.T) {
	board := with(fullAccess, EnvScoringBaseURL, "http://127.0.0.1:1", EnvScoringReadToken, "t")
	cfg, err := Load([]string{"--profile", "board"}, env(board))
	if err != nil || cfg.Strategies.Enabled() {
		t.Fatalf("unset: %+v, %v", cfg.Strategies, err)
	}
	cfg, err = Load([]string{"--profile", "board"}, env(with(board, EnvStrategyBaseURL, " http://127.0.0.1:2 ", EnvStrategyReadToken, "r")))
	if err != nil || !cfg.Strategies.Enabled() || cfg.Strategies.ApprovalToken != "" || cfg.Strategies.BaseURL != "http://127.0.0.1:2" {
		t.Fatalf("read-only: %+v, %v", cfg.Strategies, err)
	}
	cfg, err = Load([]string{"--profile", "board"}, env(with(board, EnvStrategyBaseURL, "http://127.0.0.1:2", EnvStrategyReadToken, "r", EnvStrategyApproval, "a")))
	if err != nil || cfg.Strategies.ApprovalToken != "a" {
		t.Fatalf("approval: %+v, %v", cfg.Strategies, err)
	}
	for _, partial := range [][]string{
		{EnvStrategyBaseURL, "http://127.0.0.1:2"},
		{EnvStrategyReadToken, "secret-read"},
		{EnvStrategyApproval, "secret-approval"},
		{EnvStrategyBaseURL, "http://127.0.0.1:2", EnvStrategyApproval, "secret-approval"},
	} {
		_, err := Load([]string{"--profile", "board"}, env(with(board, partial...)))
		if err == nil || strings.Contains(err.Error(), "secret-") || strings.Contains(err.Error(), "127.0.0.1:2") {
			t.Errorf("%v: err = %v", partial, err)
		}
	}
	cfg, err = Load([]string{"--profile", "retro"}, env(with(fullAccess, EnvStrategyApproval, "a")))
	if err != nil || cfg.Strategies != (Strategies{}) {
		t.Fatalf("retro ignores strategy settings: %+v, %v", cfg.Strategies, err)
	}
}

func TestBoardLiveTapeGate(t *testing.T) {
	readers := []string{
		EnvBoardPostgresDSN, "postgres://reader:synthetic@db.example.test/board",
		EnvBoardRedisDSN, "redis://cache.example.test",
		EnvBoardKeyPrefix, "keys:",
	}
	board := []string{"--profile", BoardProfile}
	load := func(prefix, tape string) (BoardData, error) {
		input := with(fullAccess, readers...)
		input[EnvBoardStreamPrefix] = prefix
		if tape != "" {
			input[EnvBoardLiveTape] = tape
		}
		cfg, err := Load(board, env(input))
		if err != nil {
			return BoardData{}, err
		}
		return cfg.BoardData, nil
	}
	for _, tc := range []struct {
		name, prefix, tape string
		want               bool
	}{
		{"unset keeps the kistape prefix gate", "kistape:", "", true},
		{"unset skips other prefixes", "streams:", "", false},
		{"explicit off wins over kistape", "kistape:", "off", false},
		{"explicit on wins over other prefixes", "streams:", "on", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, err := load(tc.prefix, tc.tape)
			if err != nil {
				t.Fatal(err)
			}
			if got := d.LiveTapeEnabled(); got != tc.want {
				t.Fatalf("LiveTapeEnabled() = %v, want %v", got, tc.want)
			}
		})
	}
	input := with(fullAccess, readers...)
	input[EnvBoardStreamPrefix] = "kistape:"
	input[EnvBoardLiveTape] = "sometimes"
	if _, err := Load(board, env(input)); err == nil || !strings.Contains(err.Error(), EnvBoardLiveTape) {
		t.Fatalf("invalid live tape value was not refused naming the setting: %v", err)
	}
}

func TestOrderBoardSettingsGoTogetherAndOnlyForBoard(t *testing.T) {
	board := with(fullAccess, EnvScoringBaseURL, "http://127.0.0.1:1", EnvScoringReadToken, "t")
	cfg, err := Load([]string{"--profile", "board"}, env(board))
	if err != nil || cfg.OrderBoard.Enabled() {
		t.Fatalf("unset: %+v, %v", cfg.OrderBoard, err)
	}
	cfg, err = Load([]string{"--profile", "board"}, env(with(board, EnvOrderApprovalBaseURL, " http://127.0.0.1:2 ", EnvOrderApprovalToken, "a")))
	if err != nil || !cfg.OrderBoard.Enabled() || cfg.OrderBoard.LevelPlansToken != "" || cfg.OrderBoard.BaseURL != "http://127.0.0.1:2" {
		t.Fatalf("without level plans: %+v, %v", cfg.OrderBoard, err)
	}
	cfg, err = Load([]string{"--profile", "board"}, env(with(board, EnvOrderApprovalBaseURL, "http://127.0.0.1:2", EnvOrderApprovalToken, "a", EnvLevelPlansToken, " l ")))
	if err != nil || cfg.OrderBoard.LevelPlansToken != "l" {
		t.Fatalf("with level plans: %+v, %v", cfg.OrderBoard, err)
	}
	for _, partial := range [][]string{
		{EnvOrderApprovalBaseURL, "http://127.0.0.1:2"},
		{EnvOrderApprovalToken, "secret-approval"},
		{EnvLevelPlansToken, "secret-level"},
		{EnvOrderApprovalBaseURL, "http://127.0.0.1:2", EnvLevelPlansToken, "secret-level"},
	} {
		_, err := Load([]string{"--profile", "board"}, env(with(board, partial...)))
		if err == nil || strings.Contains(err.Error(), "secret-") || strings.Contains(err.Error(), "127.0.0.1:2") {
			t.Errorf("%v: err = %v", partial, err)
		}
	}
	cfg, err = Load([]string{"--profile", "retro"}, env(with(fullAccess, EnvOrderApprovalToken, "a")))
	if err != nil || cfg.OrderBoard != (OrderBoard{}) {
		t.Fatalf("retro ignores order settings: %+v, %v", cfg.OrderBoard, err)
	}
}

func TestBoardReaderClientIDsAreOptionalAndSplit(t *testing.T) {
	cfg, err := Load([]string{"--profile", "retro"}, env(fullAccess))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Access.BoardReaderClientIDs) != 0 || !cfg.Access.Configured() {
		t.Fatalf("unset: ids = %q, configured = %v", cfg.Access.BoardReaderClientIDs, cfg.Access.Configured())
	}
	cfg, err = Load([]string{"--profile", "retro"}, env(with(fullAccess, EnvBoardReaderClientIDs, " a.access, ,b.access ")))
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Access.BoardReaderClientIDs; len(got) != 2 || got[0] != "a.access" || got[1] != "b.access" {
		t.Fatalf("ids = %q", got)
	}
}

func TestMCPReaderClientIDsAreOptionalAndSeparateFromTheBoards(t *testing.T) {
	cfg, err := Load([]string{"--profile", "retro"}, env(with(fullAccess, EnvBoardReaderClientIDs, "b.access")))
	if err != nil || len(cfg.Access.MCPReaderClientIDs) != 0 {
		t.Fatalf("unset: ids = %q, err = %v", cfg.Access.MCPReaderClientIDs, err)
	}
	cfg, err = Load([]string{"--profile", "retro"}, env(with(fullAccess, EnvMCPReaderClientIDs, " a.access, ")))
	if err != nil || len(cfg.Access.MCPReaderClientIDs) != 1 || cfg.Access.MCPReaderClientIDs[0] != "a.access" || len(cfg.Access.BoardReaderClientIDs) != 0 {
		t.Fatalf("access = %+v, err = %v", cfg.Access, err)
	}
	for name, tc := range map[string]struct {
		args []string
		env  map[string]string
	}{
		"board, one id on both lists": {[]string{"--profile", "board"}, with(fullAccess, EnvMCPReaderClientIDs, "a.access", EnvBoardReaderClientIDs, "b.access,a.access")},
		"retro, one id on both lists": {[]string{"--profile", "retro"}, with(fullAccess, EnvMCPReaderClientIDs, "a.access", EnvBoardReaderClientIDs, "a.access")},
		"dev without Access":          {[]string{"--dev", "--profile", "retro"}, map[string]string{EnvMCPReaderClientIDs: "a.access"}},
	} {
		if _, err := Load(tc.args, env(tc.env)); err == nil || !strings.Contains(err.Error(), EnvMCPReaderClientIDs) || strings.Contains(err.Error(), "a.access") {
			t.Errorf("%s: err = %v, want a refusal that names the setting and not the id", name, err)
		}
	}
}

func TestPredictionsDSNIsReadForBothProfilesAndTrimmed(t *testing.T) {
	boardEnv := with(fullAccess, EnvPredictionsPostgresDSN, "  postgres://owner@h/d  ", EnvScoringBaseURL, "https://at.example")
	for _, profile := range []string{"retro", "board"} {
		cfg, err := Load([]string{"--profile", profile}, env(boardEnv))
		if err != nil {
			t.Fatalf("%s: %v", profile, err)
		}
		if cfg.PredictionsDSN != "postgres://owner@h/d" {
			t.Errorf("%s: PredictionsDSN = %q", profile, cfg.PredictionsDSN)
		}
	}
	cfg, err := Load([]string{"--profile", "retro"}, env(fullAccess))
	if err != nil || cfg.PredictionsDSN != "" {
		t.Errorf("unset: %q, %v", cfg.PredictionsDSN, err)
	}
	if !strings.Contains(Usage, EnvPredictionsPostgresDSN) {
		t.Error("Usage does not list the setting")
	}
}

func TestRetroStoredChartConfig(t *testing.T) {
	const reader = "postgres://reader@db.example.test/board"
	const writer = "postgres://writer@db.example.test/predictions"
	input := with(fullAccess, EnvStoredChartPostgresDSN, reader, EnvPredictionsPostgresDSN, writer)
	cfg, err := Load([]string{"--profile", "retro"}, env(input))
	if err != nil || cfg.StoredChartDSN != reader || cfg.BoardData.Configured() {
		t.Fatalf("retro stock reader configuration was not loaded independently: %v", err)
	}
	delete(input, EnvPredictionsPostgresDSN)
	cfg, err = Load([]string{"--profile", "retro"}, env(input))
	if err != nil || cfg.StoredChartDSN != "" {
		t.Fatalf("retro stock reader enabled without the practice tools: %v", err)
	}
}

func TestAutotraderReadsSwitch(t *testing.T) {
	for _, profile := range []string{"retro", "board"} {
		cfg, err := Load([]string{"--profile", profile}, env(fullAccess))
		if err != nil || cfg.AutoTraderReads != "http" {
			t.Fatalf("%s default = %q, err=%v; want http", profile, cfg.AutoTraderReads, err)
		}
	}
	const reader = "postgres://reader@db.example.test/board"
	cfg, err := Load([]string{"--profile", "retro"}, env(with(fullAccess, EnvAutoTraderReads, "db", EnvStoredChartPostgresDSN, reader)))
	if err != nil || cfg.AutoTraderReads != "db" || cfg.StoredChartDSN != reader {
		t.Fatalf("db switch: %+v, %v", cfg, err)
	}
	if _, err := Load([]string{"--profile", "retro"}, env(with(fullAccess, EnvAutoTraderReads, "db"))); err == nil {
		t.Fatal("accepted retro db mode without a Postgres reader")
	}
	if _, err := Load([]string{"--profile", "board"}, env(with(fullAccess, EnvAutoTraderReads, "db"))); err == nil {
		t.Fatal("accepted board db mode without the board data pool")
	}
	boardDB := with(fullAccess, EnvAutoTraderReads, "db",
		EnvBoardPostgresDSN, "postgres://reader:synthetic@db.example.test/board",
		EnvBoardRedisDSN, "redis://cache.example.test",
		EnvBoardStreamPrefix, "streams:", EnvBoardKeyPrefix, "keys:")
	if cfg, err := Load([]string{"--profile", "board"}, env(boardDB)); err != nil || cfg.AutoTraderReads != "db" || !cfg.BoardData.Configured() {
		t.Fatalf("board db mode with pool: %+v, %v", cfg, err)
	}
	if _, err := Load([]string{"--profile", "retro"}, env(with(fullAccess, EnvAutoTraderReads, "memory"))); err == nil {
		t.Fatal("accepted an unknown autotrader_reads value")
	}
	if !strings.Contains(Usage, EnvAutoTraderReads) {
		t.Error("Usage does not list the setting")
	}
}

func TestQuizWriterAUDConfig(t *testing.T) {
	cfg, err := Load([]string{"--profile", "retro"}, env(with(fullAccess, EnvQuizWriterAUDs, "writer-a=aud-a, writer-b=aud-b")))
	if err != nil || len(cfg.QuizWriterAUDs) != 2 || cfg.QuizWriterAUDs["aud-a"] != "writer-a" || cfg.QuizWriterAUDs["aud-b"] != "writer-b" {
		t.Fatalf("writer map = %v, err = %v", cfg.QuizWriterAUDs, err)
	}
	for _, bad := range []string{"writer-a", "=foo", "writer-a=foo,writer-b=foo", "writer-a=" + fullAccess[EnvAccessAUD]} {
		if _, err := Load([]string{"--profile", "retro"}, env(with(fullAccess, EnvQuizWriterAUDs, bad))); err == nil {
			t.Errorf("accepted invalid config: %q", bad)
		}
	}
}

func TestAutoTraderReadsSwitchReusesBoardPoolDefault(t *testing.T) {
	cfg, err := Load([]string{"--profile", "retro"}, env(fullAccess))
	if err != nil || cfg.AutoTraderReads != "http" {
		t.Fatalf("retro default = %q, %v", cfg.AutoTraderReads, err)
	}
	if _, err := Load([]string{"--profile", "retro"}, env(with(fullAccess, EnvAutoTraderReads, "secret-mode"))); err == nil ||
		!strings.Contains(err.Error(), EnvAutoTraderReads) || strings.Contains(err.Error(), "secret-mode") {
		t.Fatalf("invalid switch err = %v", err)
	}
	boardData := with(fullAccess,
		EnvBoardPostgresDSN, "postgres://reader:synthetic@db.example.test/board",
		EnvBoardRedisDSN, "redis://cache.example.test",
		EnvBoardStreamPrefix, "streams:", EnvBoardKeyPrefix, "keys:")
	cfg, err = Load([]string{"--profile", BoardProfile}, env(boardData))
	if err != nil || cfg.AutoTraderReads != "db" || !cfg.BoardData.Configured() {
		t.Fatalf("board pool default = %q, %+v, %v", cfg.AutoTraderReads, cfg.BoardData, err)
	}
	cfg, err = Load([]string{"--profile", BoardProfile}, env(with(boardData, EnvAutoTraderReads, " http ")))
	if err != nil || cfg.AutoTraderReads != "http" {
		t.Fatalf("http rollback = %q, %v", cfg.AutoTraderReads, err)
	}
	cfg, err = Load([]string{"--profile", BoardProfile}, env(with(boardData, EnvAutoTraderReads, " DB ")))
	if err != nil || cfg.AutoTraderReads != "db" {
		t.Fatalf("explicit db = %q, %v", cfg.AutoTraderReads, err)
	}
}
