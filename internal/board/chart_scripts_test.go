package board

import (
	"os"
	"regexp"
	"strings"
	"testing"

	at "github.com/mgh3326/factortrail/internal/providers/autotrader"
)

// Every template block that calls pivotChartURL must load the chart's two
// scripts, the vendored library first, or the lazy chart fragment has nothing to
// draw with (hk 8879). A block is a {{define}} body, so the rule holds per page.
func TestPagesThatEmbedTheChartLoadBothScripts(t *testing.T) {
	define := regexp.MustCompile(`\{\{define "([^"]+)"\}\}`)
	lib := `{{asset "lightweight-charts.standalone.production.js"}}`
	script := `{{asset "chart.js"}}`
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	embedding := 0
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".html") {
			continue
		}
		src, err := os.ReadFile(entry.Name())
		if err != nil {
			t.Fatal(err)
		}
		text := string(src)
		starts := define.FindAllStringSubmatchIndex(text, -1)
		for i, loc := range starts {
			end := len(text)
			if i+1 < len(starts) {
				end = starts[i+1][0]
			}
			block := text[loc[0]:end]
			if !strings.Contains(block, "pivotChartURL") {
				continue
			}
			embedding++
			name := text[loc[2]:loc[3]]
			libAt, scriptAt := strings.Index(block, lib), strings.Index(block, script)
			if libAt < 0 || scriptAt < 0 || libAt > scriptAt {
				t.Errorf("%s: block %q embeds pivotChartURL but does not load %s then %s", entry.Name(), name, lib, script)
			}
		}
	}
	if embedding == 0 {
		t.Fatal("no template block embeds pivotChartURL; the check would prove nothing")
	}
}

// The run page (/symbol?run=) is the one a candidate row opens. It embeds the
// lazy chart too, so it must load both scripts with the chart.
func TestSymbolRunPageLoadsTheChartWithItsScripts(t *testing.T) {
	run := testRun("kr")
	run.Symbol = "005930"
	run.Boards["buy"] = []at.ScoringRow{{Symbol: run.Symbol}}
	h := chartHandlerFor(t, newChartUpstream(t), &fixture{run: run})
	body := request(t, h, "GET", "/symbol?market=kr&run="+runID+"&symbol=005930", false, 200)
	requireText(t, body,
		`id="symbol-chart"`,
		`src="`+assetURL("lightweight-charts.standalone.production.js")+`"`,
		`src="`+assetURL("chart.js")+`"`,
	)
	if strings.Index(body, assetURL("lightweight-charts.standalone.production.js")) > strings.Index(body, assetURL("chart.js")) {
		t.Error("the vendored chart library must load before chart.js")
	}
}
