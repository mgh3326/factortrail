package observe

import "testing"

func TestBoardRouteGivesEveryPageItsOwnLabel(t *testing.T) {
	for _, path := range []string{
		"/", "/kr-analysis", "/kr-analysis/run", "/kr-analysis/status", "/patterns", "/plans", "/signals",
		"/zones", "/risk-reward-record", "/symbol/chart/practice", "/symbol/chart/lines/retire",
		"/movers/market-snapshot", "/strategies", "/order-approvals/loss-cut-confirm",
	} {
		if got := BoardRoute(path); got != path {
			t.Fatalf("BoardRoute(%q) = %q, want its own label", path, got)
		}
	}
	if got := BoardRoute("/assets/chart.js"); got != "/assets" {
		t.Fatalf("assets label = %q", got)
	}
	if got := BoardRoute("/no-such-page"); got != labelOther {
		t.Fatalf("unknown path label = %q, want other", got)
	}
}
