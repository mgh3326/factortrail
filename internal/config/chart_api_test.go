package config

import (
	"strings"
	"testing"
)

var chartToken = strings.Repeat("t", 17)

func TestChartAPIUnsetLeavesTheReadersInPlace(t *testing.T) {
	cfg, err := Load([]string{"--profile", "retro"}, env(fullAccess))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ChartAPI != (ChartAPI{}) {
		t.Fatalf("chart API = %+v, want unset", cfg.ChartAPI)
	}
}

func TestChartAPIAcceptsLoopbackURLWithToken(t *testing.T) {
	m := with(fullAccess, EnvChartAPIURL, "http://127.0.0.1:8793", EnvChartAPIToken, chartToken)
	cfg, err := Load([]string{"--profile", "retro"}, env(m))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ChartAPI.URL != "http://127.0.0.1:8793" || cfg.ChartAPI.Token != chartToken {
		t.Fatalf("chart API = %+v", cfg.ChartAPI)
	}
}

func TestChartAPIRefusesPartialOrInvalidSettings(t *testing.T) {
	for name, extra := range map[string]map[string]string{
		"url without token": {EnvChartAPIURL: "http://127.0.0.1:8793"},
		"token without url": {EnvChartAPIToken: chartToken},
		"non-loopback url":  {EnvChartAPIURL: "http://chart.example.com:8793", EnvChartAPIToken: chartToken},
		"short token":       {EnvChartAPIURL: "http://127.0.0.1:8793", EnvChartAPIToken: "short"},
		"url with a path":   {EnvChartAPIURL: "http://127.0.0.1:8793/v1", EnvChartAPIToken: chartToken},
	} {
		if _, err := Load([]string{"--profile", "retro"}, env(with(fullAccess, mapPairs(extra)...))); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestChartAPIErrorsDoNotEchoTheToken(t *testing.T) {
	_, err := Load([]string{"--profile", "retro"}, env(with(fullAccess,
		EnvChartAPIURL, "http://chart.example.com:8793", EnvChartAPIToken, chartToken)))
	if err == nil {
		t.Fatal("non-loopback URL accepted")
	}
	if strings.Contains(err.Error(), chartToken) || strings.Contains(err.Error(), "chart.example.com") {
		t.Fatalf("error echoes a setting value: %v", err)
	}
}

func mapPairs(m map[string]string) []string {
	out := make([]string, 0, 2*len(m))
	for k, v := range m {
		out = append(out, k, v)
	}
	return out
}
