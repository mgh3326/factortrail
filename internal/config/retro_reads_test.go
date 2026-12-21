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
	cfg, err = Load([]string{"--profile", "retro"}, env(with(fullAccess, EnvBoardPostgresDSN, dsn)))
	if err != nil || cfg.AutoTraderReads != "db" || cfg.AutoTraderReadsExplicit || cfg.BoardData.PostgresDSN != strings.TrimSpace(dsn) || cfg.BoardData.Configured() {
		t.Fatalf("retro shared pool = %q mode=%q explicit=%v configured=%v, err=%v",
			cfg.BoardData.PostgresDSN, cfg.AutoTraderReads, cfg.AutoTraderReadsExplicit, cfg.BoardData.Configured(), err)
	}
	cfg, err = Load([]string{"--profile", "retro"}, env(with(fullAccess, EnvBoardPostgresDSN, dsn, EnvAutoTraderReads, " HTTP ")))
	if err != nil || cfg.AutoTraderReads != "http" || !cfg.AutoTraderReadsExplicit {
		t.Fatalf("HTTP rollback mode = %q explicit=%v, err=%v", cfg.AutoTraderReads, cfg.AutoTraderReadsExplicit, err)
	}
	cfg, err = Load([]string{"--profile", "retro"}, env(with(fullAccess, EnvBoardPostgresDSN, dsn, EnvAutoTraderReads, " DB ")))
	if err != nil || cfg.AutoTraderReads != "db" || !cfg.AutoTraderReadsExplicit {
		t.Fatalf("explicit DB mode = %q explicit=%v, err=%v", cfg.AutoTraderReads, cfg.AutoTraderReadsExplicit, err)
	}
	_, err = Load([]string{"--profile", "retro"}, env(with(fullAccess, EnvAutoTraderReads, "sql")))
	if err == nil || !strings.Contains(err.Error(), EnvAutoTraderReads) || strings.Contains(err.Error(), "sql") {
		t.Fatalf("invalid switch error = %v", err)
	}
}
