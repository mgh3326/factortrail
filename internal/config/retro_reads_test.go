package config

import (
	"strings"
	"testing"
)

func TestRetroMockReadsFollowSharedAutoTraderReadsSwitch(t *testing.T) {
	cfg, err := Load([]string{"--profile", "retro"}, env(fullAccess))
	if err != nil || cfg.AutoTraderReads != "http" {
		t.Fatalf("without board PostgreSQL AutoTraderReads = %q, %v; want http", cfg.AutoTraderReads, err)
	}
	dsn := "  postgres://reader:synthetic@db.example.test/board  "
	chart := "  postgres://reader:synthetic@db.example.test/chart  "
	if _, err = Load([]string{"--profile", "retro"}, env(with(fullAccess, EnvBoardPostgresDSN, dsn))); err == nil || !strings.Contains(err.Error(), EnvStoredChartPostgresDSN) {
		t.Fatalf("retro db default without stored chart error = %v, want %s required", err, EnvStoredChartPostgresDSN)
	}
	cfg, err = Load([]string{"--profile", "retro"}, env(with(fullAccess, EnvBoardPostgresDSN, dsn, EnvStoredChartPostgresDSN, chart)))
	if err != nil || cfg.AutoTraderReads != "db" || cfg.BoardData.PostgresDSN != strings.TrimSpace(dsn) ||
		cfg.StoredChartDSN != strings.TrimSpace(chart) || cfg.BoardData.Configured() {
		t.Fatalf("retro shared pool = %q stored chart = %q mode=%q configured=%v, err=%v",
			cfg.BoardData.PostgresDSN, cfg.StoredChartDSN, cfg.AutoTraderReads, cfg.BoardData.Configured(), err)
	}
	cfg, err = Load([]string{"--profile", "retro"}, env(with(fullAccess, EnvBoardPostgresDSN, dsn, EnvAutoTraderReads, " HTTP ")))
	if err != nil || cfg.AutoTraderReads != "http" {
		t.Fatalf("HTTP rollback mode = %q, err=%v", cfg.AutoTraderReads, err)
	}
	cfg, err = Load([]string{"--profile", "retro"}, env(with(fullAccess, EnvBoardPostgresDSN, dsn, EnvStoredChartPostgresDSN, chart, EnvAutoTraderReads, " DB ")))
	if err != nil || cfg.AutoTraderReads != "db" {
		t.Fatalf("explicit DB mode = %q, err=%v", cfg.AutoTraderReads, err)
	}
	_, err = Load([]string{"--profile", "retro"}, env(with(fullAccess, EnvAutoTraderReads, "sql")))
	if err == nil || !strings.Contains(err.Error(), EnvAutoTraderReads) || strings.Contains(err.Error(), "sql") {
		t.Fatalf("invalid switch error = %v", err)
	}
}
