package mcp

import (
	"fmt"
	"sort"
	"strings"

	gmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

// tool is one row of the static tool table. Adding a tool is one row here
// plus its handler: register adds the tool to a server with the SDK's typed
// AddTool, and name must equal the name it registers. The Retro backend is
// the tool's upstream; it may be nil, and the handler then answers that the
// upstream is not configured.
type tool struct {
	name     string
	register func(*gmcp.Server, Retro)
}

// profiles is the static profile table. A server starts with exactly one of
// these; there is no dynamic filtering and no default profile.
//
// The retro profile holds twelve tools, each one operation of the pinned
// auto_trader retro/v1 contract; a tool's name is its operationId. Newer
// contract operations for board consumers have no tool here. NewHandler also
// registers the broker-backed holdings tool for this profile.
//
// The board profile has no static tool: its one tool, board_page, is added
// by NewHandler when Options.Board is set, because it needs the board process's
// in-process page reader.
var profiles = map[string][]tool{
	"retro": retroTools,
	"board": nil,
}

var retroTools = []tool{
	{"retro_day", registerRetroDay},
	{"retro_symbol", registerRetroSymbol},
	{"retro_funnel", registerRetroFunnel},
	{"retro_scoreboard", registerRetroScoreboard},
	{"retro_positions", registerRetroPositions},
	{"mock_experiments", registerMockExperiments},
	{"mock_round_trips", registerMockRoundTrips},
	{"get_bars", registerGetBars},
	{"data_gaps", registerDataGaps},
	{"retro_trades", registerRetroTrades},
	{"retro_decisions", registerRetroDecisions},
	{"retro_timeline", registerRetroTimeline},
}

// liveReaderTools is the closed list an MCP reader service token sees and can
// call. Every one only reads: none writes a Factortrail record or sends an
// upstream anything but a GET. A tool added to the profile stays out until it
// is named here.
var liveReaderTools = []string{
	"retro_day", "retro_symbol", "retro_decisions", "retro_trades", "retro_timeline", "retro_funnel",
	"retro_scoreboard", "retro_positions", "get_bars", "data_gaps", "latest_symbol", "retro_symbol_minutes", "holdings",
}

// lookupProfile returns the tools of the named profile. The name must match
// exactly: an empty or unknown name is an error, never a fallback.
func lookupProfile(name string) ([]tool, error) {
	if name == "" || strings.TrimSpace(name) == "" {
		return nil, fmt.Errorf("profile is required (known: %s)", knownProfiles())
	}
	tools, ok := profiles[name]
	if !ok {
		return nil, fmt.Errorf("unknown profile %q (known: %s)", name, knownProfiles())
	}
	return tools, nil
}

func knownProfiles() string {
	names := make([]string, 0, len(profiles))
	for n := range profiles {
		names = append(names, n)
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}
