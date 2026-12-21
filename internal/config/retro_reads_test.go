package config

import (
	"strings"
	"testing"
)

func TestAutoTraderReadsDefaultsToDBAndAcceptsHTTP(t *testing.T) {
	cfg, err := Load([]string{"--profile", "retro"}, env(fullAccess))
	if err != nil || cfg.AutoTraderReads != "db" {
		t.Fatalf("default AutoTraderReads = %q, %v; want db", cfg.AutoTraderReads, err)
	}
	for value, want := range map[string]string{"db": "db", " HTTP ": "http"} {
		cfg, err := Load([]string{"--profile", "retro"}, env(with(fullAccess, EnvAutoTraderReads, value)))
		if err != nil || cfg.AutoTraderReads != want {
			t.Fatalf("%q: AutoTraderReads = %q, %v; want %q", value, cfg.AutoTraderReads, err, want)
		}
	}
	_, err = Load([]string{"--profile", "retro"}, env(with(fullAccess, EnvAutoTraderReads, "sql")))
	if err == nil || !strings.Contains(err.Error(), EnvAutoTraderReads) || strings.Contains(err.Error(), "sql") {
		t.Fatalf("invalid switch error = %v", err)
	}
}

func TestRetroDSNIsTrimmedAndLoadedForBothProfiles(t *testing.T) {
	dsn := " postgres://reader:synthetic@db.example.test/review "
	for _, profile := range []string{"retro", BoardProfile} {
		cfg, err := Load([]string{"--profile", profile}, env(with(fullAccess, EnvRetroPostgresDSN, dsn)))
		if err != nil {
			t.Fatalf("%s: %v", profile, err)
		}
		if cfg.RetroDSN != strings.TrimSpace(dsn) {
			t.Fatalf("%s RetroDSN = %q", profile, cfg.RetroDSN)
		}
	}
	cfg, err := Load([]string{"--profile", "retro"}, env(fullAccess))
	if err != nil || cfg.RetroDSN != "" {
		t.Fatalf("unset RetroDSN = %q, %v", cfg.RetroDSN, err)
	}
}
