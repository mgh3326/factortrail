// Package config reads the service configuration from flags and environment
// variable names. Values never live in Git; the names are documented in
// docs/auth.md and in Usage.
package config

import (
	"flag"
	"fmt"
	"io"
	"net"
	"slices"
	"strconv"
	"strings"

	"github.com/mgh3326/factortrail/internal/providers/chartapi"
)

// Environment variable names.
const (
	EnvProfile                 = "FACTORTRAIL_PROFILE"
	EnvAddr                    = "FACTORTRAIL_ADDR"
	EnvPublicHost              = "FACTORTRAIL_PUBLIC_HOST"
	EnvAccessTeamDomain        = "FACTORTRAIL_ACCESS_TEAM_DOMAIN"
	EnvAccessAUD               = "FACTORTRAIL_ACCESS_AUD"
	EnvAccessAllowedEmails     = "FACTORTRAIL_ACCESS_ALLOWED_EMAILS"
	EnvQuizWriterAUDs          = "FACTORTRAIL_QUIZ_WRITER_AUDS"
	EnvBoardReaderClientIDs    = "FACTORTRAIL_BOARD_READER_CLIENT_IDS"
	EnvMCPReaderClientIDs      = "FACTORTRAIL_MCP_READER_CLIENT_IDS"
	EnvBoardPostgresDSN        = "FACTORTRAIL_BOARD_POSTGRES_DSN"
	EnvAutoTraderReads         = "FACTORTRAIL_AUTOTRADER_READS"
	EnvBoardRedisDSN           = "FACTORTRAIL_BOARD_REDIS_DSN"
	EnvBoardStreamPrefix       = "FACTORTRAIL_BOARD_REDIS_STREAM_PREFIX"
	EnvBoardKeyPrefix          = "FACTORTRAIL_BOARD_REDIS_KEY_PREFIX"
	EnvBoardLiveTape           = "FACTORTRAIL_BOARD_LIVE_TAPE"
	EnvStoredChartPostgresDSN  = "FACTORTRAIL_STORED_CHART_POSTGRES_DSN"
	EnvPredictionsPostgresDSN  = "FACTORTRAIL_PREDICTIONS_POSTGRES_DSN"
	EnvChartAPIURL             = "FACTORTRAIL_CHART_API_URL"
	EnvBracketPlansAPIEnabled  = "BRACKET_PLANS_API_ENABLED"
	EnvBracketPlansToken       = "BRACKET_PLANS_TOKEN"
	EnvChartAPIToken           = "FACTORTRAIL_CHART_API_TOKEN"
	EnvScoringBaseURL          = "FACTORTRAIL_SCORING_BASE_URL"
	EnvScoringReadToken        = "FACTORTRAIL_SCORING_READ_TOKEN"
	EnvBenchmarkCaptureToken   = "FACTORTRAIL_BENCHMARK_CAPTURE_TOKEN"
	EnvMinuteRequestToken      = "FACTORTRAIL_RESEARCH_MINUTES_REQUEST_TOKEN"
	EnvCollectionStatusToken   = "FACTORTRAIL_COLLECTION_STATUS_TOKEN"
	EnvCollectionUsageRedisDSN = "FACTORTRAIL_COLLECTION_USAGE_REDIS_DSN"
	EnvStrategyBaseURL         = "FACTORTRAIL_STRATEGY_BASE_URL"
	EnvStrategyReadToken       = "FACTORTRAIL_STRATEGY_READ_TOKEN"
	EnvStrategyApproval        = "FACTORTRAIL_STRATEGY_APPROVAL_TOKEN"
	EnvOrderApprovalBaseURL    = "FACTORTRAIL_ORDER_APPROVAL_BASE_URL"
	EnvOrderApprovalToken      = "FACTORTRAIL_ORDER_APPROVAL_TOKEN"
	EnvLevelPlansToken         = "FACTORTRAIL_LEVEL_PLANS_TOKEN"
	BoardProfile               = "board"
	EnvRetroBaseURL            = "FACTORTRAIL_RETRO_BASE_URL"
	EnvRetroTokenFile          = "FACTORTRAIL_RETRO_TOKEN_FILE"
	EnvMetricsAddr             = "FACTORTRAIL_METRICS_ADDR"
	EnvSentryDSN               = "FACTORTRAIL_SENTRY_DSN"
	EnvSentryEnvironment       = "FACTORTRAIL_SENTRY_ENVIRONMENT"
)

// The default profile listeners bind to different loopback ports.
const (
	DefaultAddr      = "127.0.0.1:8820"
	DefaultBoardAddr = "127.0.0.1:8821"
)

// Usage documents the serve flags and environment names.
const Usage = `usage: factortrail serve [flags]

flags (a flag overrides its environment variable):
  --profile NAME       retro or board (required; env ` + EnvProfile + `)
  --addr HOST:PORT     listen address (env ` + EnvAddr + `)
                       defaults: retro ` + DefaultAddr + `, board ` + DefaultBoardAddr + `
  --public-host HOST   the one trusted public Host header value behind a
                       reverse proxy (env ` + EnvPublicHost + `)
  --dev                local testing only: loopback bind only, Access optional

environment only:
  ` + EnvAccessTeamDomain + `   Cloudflare Access team domain
  ` + EnvAccessAUD + `           Access application audience tag
  ` + EnvAccessAllowedEmails + `  comma-separated operator email allowlist
  ` + EnvQuizWriterAUDs + `  optional, retro quiz: comma-separated writer=aud pairs
  ` + EnvBoardReaderClientIDs + `  optional, board only: comma-separated Cloudflare service-token
                       Client IDs admitted for read-only GET and HEAD requests
  ` + EnvMCPReaderClientIDs + `  optional, retro only: comma-separated Cloudflare service-token
                       Client IDs admitted to /mcp for the read-only tool set

All three Access settings are required for board. For retro, all are required
unless --dev is given; a partial set is always refused.

  ` + EnvScoringBaseURL + `     auto_trader API origin for candidate scoring and latest minutes
  ` + EnvScoringReadToken + `   candidate-scoring read token (board only)
  ` + EnvBenchmarkCaptureToken + `   benchmark capture token (board only; optional)
  ` + EnvMinuteRequestToken + `   on-demand minute read/request token (optional)
  ` + EnvCollectionStatusToken + `  수집 상태 조회 토큰 (board 프로필에서 사용; 미설정 시 탭에서 조회 불가)
  ` + EnvCollectionUsageRedisDSN + `  보드·MCP 조회 기록 Redis URL (두 프로필에서 같은 URL 설정 시 공유)
  ` + EnvStrategyBaseURL + `     auto_trader strategy API origin (board only; enables /strategies)
  ` + EnvStrategyReadToken + `   strategy list read token (required with the base URL)
  ` + EnvStrategyApproval + `   strategy approve/pause token (optional; buttons stay hidden when unset)
  ` + EnvOrderApprovalBaseURL + `  auto_trader order approval API origin (board only; enables /order-approvals)
  ` + EnvOrderApprovalToken + `     주문 승인·승인 요청 토큰 (required with the base URL)
  ` + EnvLevelPlansToken + `        레벨 플랜 읽기 토큰 (optional; without it 후보 상세 shows 플랜 읽기 꺼져 있음)

Optional direct board readers require all four settings:
  ` + EnvBoardPostgresDSN + `
  ` + EnvBoardRedisDSN + `
  ` + EnvBoardStreamPrefix + `
  ` + EnvBoardKeyPrefix + `
  ` + EnvBoardLiveTape + `   live Fillwire trade tape: on/off (unset runs it only with the kistape: stream prefix)

Direct auto_trader reads for candidate scoring, level plans, strategy registry,
barlab results and get_bars (default follows board PostgreSQL configuration;
use http for rollback):
  ` + EnvAutoTraderReads + `  auto_trader read path: db or http (default follows board PostgreSQL configuration)
  ` + EnvRetroBaseURL + `       base URL of the auto_trader retro/v1 API
  ` + EnvRetroTokenFile + `     path of the file that holds the read token

Chart predictions (Factortrail's own factortrail schema; AT tables stay read-only):
  ` + EnvPredictionsPostgresDSN + `
                       write pool URL of the factortrail schema, same rules as the board
                       DSN. Set: the retro profile lists chart_prediction_record,
                       chart_prediction_list, chart_prediction_scores, chart_bars_until, chart_structure_until
                       and chart_annotations and trade_plan_record, trade_plan_list and trade_plan_scores,
                       and the board lists trade plans on /plans and marks predictions on its 1h symbol chart. Unset:
                       those tools are not registered and the chart shows no predictions. ` + "`factortrail migrate`" + ` must run with the schema owner's
                       URL; ` + "`serve`" + ` must run with a non-owner role that has schema USAGE,
                       SELECT and INSERT on the tables and USAGE on the identity sequences
                       only. The append-only and server-clock guarantees hold for that
                       role; the schema owner can disable the triggers.
                       Chart lines (hk 8843): the same DSN also turns on chart_line_save,
                       chart_line_list and chart_line_retire and the board's drawing of
                       saved lines on upbit and binance charts. The serve role also needs
                       UPDATE on chart_lines.retired_at alone (a line is only inserted or
                       retired; the triggers refuse every other change).

Chart API (fillwire's chart read-through; unset: the prediction tools read AT and Binance):
  ` + EnvChartAPIURL + `    loopback base URL of the chart API (http or https)
  ` + EnvChartAPIToken + `  its bearer token, at least 16 characters; set both or neither

브래킷 계획:
  ` + EnvBracketPlansAPIEnabled + `  fillwire 브래킷 계획 조회 API (기본값 false)
  ` + EnvBracketPlansToken + `  fillwire 조회 토큰

  ` + EnvMetricsAddr + `        loopback IP:port for the Prometheus /metrics listener (off when unset)
  ` + EnvSentryDSN + `          Sentry DSN; error reporting is off when unset
  ` + EnvSentryEnvironment + `  optional Sentry environment name

The two retro upstream settings go together for both profiles: both set, or
both unset. With neither, the retro tools answer that the upstream is not
configured and the board runs without retro. One without the other
is refused. The token is read from the file once at start and never from
argv or the environment.
`

// Access holds the Cloudflare Access settings.
type Access struct {
	TeamDomain    string
	AUD           string
	AllowedEmails []string
	// BoardReaderClientIDs optionally admits Cloudflare service tokens, by
	// Client ID, to the board for GET and HEAD only. It never applies to MCP.
	BoardReaderClientIDs []string
	// MCPReaderClientIDs optionally admits Cloudflare service tokens, by Client
	// ID, to the retro profile's /mcp, where they see only the read-only tool
	// set. It never applies to the board.
	MCPReaderClientIDs []string
}

// Configured reports whether all three settings are present.
func (a Access) Configured() bool {
	return a.TeamDomain != "" && a.AUD != "" && len(a.AllowedEmails) > 0
}

// ChartAPI is fillwire's chart read-through API: its loopback base URL and
// bearer token. Both are empty when the API is not configured.
type ChartAPI struct {
	URL   string
	Token string
}

// Upstream holds the auto_trader retro/v1 settings.
type Upstream struct {
	BaseURL   string
	TokenFile string
}

// Configured reports whether both settings are present.
func (u Upstream) Configured() bool {
	return u.BaseURL != "" && u.TokenFile != ""
}

// Sentry holds the error-reporting settings. Reporting is on only with a DSN.
type Sentry struct {
	DSN         string
	Environment string
}

// BoardData names the optional direct data sources for the board process.
type BoardData struct {
	PostgresDSN  string
	RedisDSN     string
	StreamPrefix string
	KeyPrefix    string
	// LiveTape is the explicit live-tape switch: "on" starts the Fillwire
	// trade tape, "off" skips it, and "" keeps the historical kistape:
	// stream-prefix gate. Load refuses any other value.
	LiveTape string
}

func (d BoardData) Configured() bool {
	return d.PostgresDSN != "" && d.RedisDSN != "" && d.StreamPrefix != "" && d.KeyPrefix != ""
}

// LiveTapeEnabled reports whether the live Fillwire trade tape runs: the
// explicit LiveTape switch wins, and unset keeps today's behavior of running
// only when the stream prefix is kistape:.
func (d BoardData) LiveTapeEnabled() bool {
	switch strings.ToLower(d.LiveTape) {
	case "on", "1", "true", "yes":
		return true
	case "off", "0", "false", "no":
		return false
	default:
		return d.StreamPrefix == "kistape:"
	}
}

// Strategies holds the optional strategy page settings. The page is on only
// with the base URL and read token; approval buttons need the approval token
// as well.
type Strategies struct {
	BaseURL       string
	ReadToken     string
	ApprovalToken string
}

// Enabled reports whether the strategies page is configured.
func (s Strategies) Enabled() bool { return s.BaseURL != "" && s.ReadToken != "" }

// OrderBoard holds the optional order approval settings. The approval inbox and
// order request pages are on only with the base URL and approval token; the
// candidate detail reads level plans only with the level plan token as well.
type OrderBoard struct {
	BaseURL         string
	ApprovalToken   string
	LevelPlansToken string
}

// Enabled reports whether the order approval pages are configured.
func (o OrderBoard) Enabled() bool { return o.BaseURL != "" && o.ApprovalToken != "" }

// Config is the validated serve configuration.
type Config struct {
	// Profile is the requested tool profile name, trimmed. The profile table
	// in internal/mcp decides whether it exists.
	Profile    string
	Addr       string
	PublicHost string
	// Dev is local-testing mode: loopback bind only, Access optional.
	Dev bool
	// MetricsAddr is the loopback address of the /metrics listener. Empty
	// means no metrics listener is started.
	MetricsAddr             string
	ScoringBaseURL          string
	BracketPlansAPIEnabled  bool
	BracketPlansToken       string
	ScoringReadToken        string
	BenchmarkCaptureToken   string
	MinuteRequestToken      string
	CollectionStatusToken   string
	CollectionUsageRedisDSN string
	// PredictionsDSN is the write pool URL of the factortrail schema. Empty
	// means no prediction tools. Its URL rules are checked where the pool is
	// opened (internal/providers/predictions).
	PredictionsDSN string
	// StoredChartDSN is the optional read-only stock chart database for retro.
	StoredChartDSN string
	QuizWriterAUDs map[string]string
	// ChartAPI is the fillwire chart API. Empty means the AT and Binance readers
	// serve the prediction tools.
	ChartAPI        ChartAPI
	Access          Access
	Upstream        Upstream
	Sentry          Sentry
	BoardData       BoardData
	AutoTraderReads string
	Strategies      Strategies
	OrderBoard      OrderBoard
}

// Load parses the arguments after "serve" and the environment, and refuses
// any combination the service must not start with. Errors name settings, not
// their values.
func Load(args []string, getenv func(string) string) (Config, error) {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	profile := fs.String("profile", "", "")
	addr := fs.String("addr", "", "")
	publicHost := fs.String("public-host", "", "")
	dev := fs.Bool("dev", false, "")
	if err := fs.Parse(args); err != nil {
		return Config{}, err
	}
	if fs.NArg() != 0 {
		return Config{}, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}

	pick := func(flagValue, envName string) string {
		if v := strings.TrimSpace(flagValue); v != "" {
			return v
		}
		return strings.TrimSpace(getenv(envName))
	}
	cfg := Config{
		Profile:    pick(*profile, EnvProfile),
		Addr:       pick(*addr, EnvAddr),
		PublicHost: pick(*publicHost, EnvPublicHost),
		Dev:        *dev,
		Access: Access{
			TeamDomain:           strings.TrimSpace(getenv(EnvAccessTeamDomain)),
			AUD:                  strings.TrimSpace(getenv(EnvAccessAUD)),
			AllowedEmails:        splitList(getenv(EnvAccessAllowedEmails)),
			BoardReaderClientIDs: splitList(getenv(EnvBoardReaderClientIDs)),
			MCPReaderClientIDs:   splitList(getenv(EnvMCPReaderClientIDs)),
		},
		Upstream: Upstream{
			BaseURL:   strings.TrimSpace(getenv(EnvRetroBaseURL)),
			TokenFile: strings.TrimSpace(getenv(EnvRetroTokenFile)),
		},
		MetricsAddr: strings.TrimSpace(getenv(EnvMetricsAddr)),
		Sentry: Sentry{
			DSN:         strings.TrimSpace(getenv(EnvSentryDSN)),
			Environment: strings.TrimSpace(getenv(EnvSentryEnvironment)),
		},
	}
	for _, entry := range splitList(getenv(EnvQuizWriterAUDs)) {
		writer, aud, ok := strings.Cut(entry, "=")
		writer, aud = strings.TrimSpace(writer), strings.TrimSpace(aud)
		if !ok || writer == "" || len(writer) > 64 || aud == "" || aud == cfg.Access.AUD || cfg.QuizWriterAUDs[aud] != "" {
			return Config{}, fmt.Errorf("%s requires writer=aud pairs with unique, non-operator audiences and writer names of at most 64 bytes", EnvQuizWriterAUDs)
		}
		if cfg.QuizWriterAUDs == nil {
			cfg.QuizWriterAUDs = make(map[string]string)
		}
		cfg.QuizWriterAUDs[aud] = writer
	}

	if len(cfg.Access.MCPReaderClientIDs) > 0 {
		// Both checks hold for every profile and in dev mode: the board would
		// otherwise admit an MCP token as its own reader, and without the
		// verifier a reader would get the operator's tools.
		if !cfg.Access.Configured() {
			return Config{}, fmt.Errorf("%s requires all three Access settings", EnvMCPReaderClientIDs)
		}
		for _, id := range cfg.Access.MCPReaderClientIDs {
			if slices.Contains(cfg.Access.BoardReaderClientIDs, id) {
				return Config{}, fmt.Errorf("%s and %s must not share a Client ID", EnvMCPReaderClientIDs, EnvBoardReaderClientIDs)
			}
		}
	}

	if cfg.Addr == "" {
		cfg.Addr = DefaultAddr
		if cfg.Profile == BoardProfile {
			cfg.Addr = DefaultBoardAddr
		}
	}

	if _, err := splitHostPort(cfg.Addr); err != nil {
		return Config{}, err
	}
	if cfg.Dev {
		if err := checkLoopback(cfg.Addr); err != nil {
			return Config{}, fmt.Errorf("dev mode: %w", err)
		}
	}

	if cfg.MetricsAddr != "" {
		if err := checkMetricsAddr(cfg.MetricsAddr); err != nil {
			return Config{}, err
		}
	}

	cfg.ScoringBaseURL = getenv(EnvScoringBaseURL)
	cfg.AutoTraderReads = strings.ToLower(strings.TrimSpace(getenv(EnvAutoTraderReads)))
	if cfg.AutoTraderReads != "" && cfg.AutoTraderReads != "db" && cfg.AutoTraderReads != "http" {
		return Config{}, fmt.Errorf("%s must be db or http", EnvAutoTraderReads)
	}
	cfg.BenchmarkCaptureToken = strings.TrimSpace(getenv(EnvBenchmarkCaptureToken))
	cfg.MinuteRequestToken = strings.TrimSpace(getenv(EnvMinuteRequestToken))
	cfg.BracketPlansAPIEnabled = strings.EqualFold(strings.TrimSpace(getenv(EnvBracketPlansAPIEnabled)), "true")
	cfg.BracketPlansToken = strings.TrimSpace(getenv(EnvBracketPlansToken))
	cfg.CollectionStatusToken = strings.TrimSpace(getenv(EnvCollectionStatusToken))
	cfg.CollectionUsageRedisDSN = strings.TrimSpace(getenv(EnvCollectionUsageRedisDSN))
	cfg.PredictionsDSN = strings.TrimSpace(getenv(EnvPredictionsPostgresDSN))
	cfg.ChartAPI = ChartAPI{URL: strings.TrimSpace(getenv(EnvChartAPIURL)), Token: strings.TrimSpace(getenv(EnvChartAPIToken))}
	if (cfg.ChartAPI.URL == "") != (cfg.ChartAPI.Token == "") {
		return Config{}, fmt.Errorf("incomplete chart API configuration: set both %s and %s or neither",
			EnvChartAPIURL, EnvChartAPIToken)
	}
	if cfg.ChartAPI.URL != "" {
		if _, err := chartapi.New(cfg.ChartAPI.URL, cfg.ChartAPI.Token); err != nil {
			return Config{}, fmt.Errorf("invalid chart API configuration (%s, %s): %w", EnvChartAPIURL, EnvChartAPIToken, err)
		}
	}
	if cfg.Profile == BoardProfile {
		cfg.ScoringReadToken = getenv(EnvScoringReadToken)
		cfg.Strategies = Strategies{
			BaseURL:       strings.TrimSpace(getenv(EnvStrategyBaseURL)),
			ReadToken:     strings.TrimSpace(getenv(EnvStrategyReadToken)),
			ApprovalToken: strings.TrimSpace(getenv(EnvStrategyApproval)),
		}
		if cfg.Strategies != (Strategies{}) && !cfg.Strategies.Enabled() {
			return Config{}, fmt.Errorf("incomplete strategy configuration: %s and %s are required with %s or none of the three",
				EnvStrategyBaseURL, EnvStrategyReadToken, EnvStrategyApproval)
		}
		cfg.OrderBoard = OrderBoard{
			BaseURL:         strings.TrimSpace(getenv(EnvOrderApprovalBaseURL)),
			ApprovalToken:   strings.TrimSpace(getenv(EnvOrderApprovalToken)),
			LevelPlansToken: strings.TrimSpace(getenv(EnvLevelPlansToken)),
		}
		if cfg.OrderBoard != (OrderBoard{}) && !cfg.OrderBoard.Enabled() {
			return Config{}, fmt.Errorf("incomplete order approval configuration: %s and %s are required together, and %s only with both",
				EnvOrderApprovalBaseURL, EnvOrderApprovalToken, EnvLevelPlansToken)
		}
		cfg.BoardData = BoardData{
			PostgresDSN:  getenv(EnvBoardPostgresDSN),
			RedisDSN:     getenv(EnvBoardRedisDSN),
			StreamPrefix: getenv(EnvBoardStreamPrefix),
			KeyPrefix:    getenv(EnvBoardKeyPrefix),
			LiveTape:     strings.TrimSpace(getenv(EnvBoardLiveTape)),
		}
		switch strings.ToLower(cfg.BoardData.LiveTape) {
		case "", "on", "1", "true", "yes", "off", "0", "false", "no":
		default:
			return Config{}, fmt.Errorf("invalid board live tape value: set %s to on or off or unset it",
				EnvBoardLiveTape)
		}
		if cfg.BoardData != (BoardData{}) && !cfg.BoardData.Configured() {
			return Config{}, fmt.Errorf("incomplete board data configuration: set all of %s, %s, %s and %s or none",
				EnvBoardPostgresDSN, EnvBoardRedisDSN, EnvBoardStreamPrefix, EnvBoardKeyPrefix)
		}
	}
	if cfg.Profile == "retro" {
		cfg.BoardData.PostgresDSN = strings.TrimSpace(getenv(EnvBoardPostgresDSN))
	}
	if cfg.AutoTraderReads == "" {
		cfg.AutoTraderReads = "http"
		if cfg.BoardData.PostgresDSN != "" {
			cfg.AutoTraderReads = "db"
		}
	}
	if cfg.Profile == "retro" && (cfg.PredictionsDSN != "" || cfg.AutoTraderReads == "db") {
		cfg.StoredChartDSN = strings.TrimSpace(getenv(EnvStoredChartPostgresDSN))
	}
	if cfg.AutoTraderReads == "db" {
		switch cfg.Profile {
		case "retro":
			if cfg.StoredChartDSN == "" {
				return Config{}, fmt.Errorf("%s=db requires the read-only Postgres reader %s",
					EnvAutoTraderReads, EnvStoredChartPostgresDSN)
			}
		case BoardProfile:
			if !cfg.BoardData.Configured() {
				return Config{}, fmt.Errorf("%s=db requires the board read-only Postgres reader (%s with the board data settings)",
					EnvAutoTraderReads, EnvBoardPostgresDSN)
			}
		}
	}
	if (cfg.Upstream.BaseURL == "") != (cfg.Upstream.TokenFile == "") {
		return Config{}, fmt.Errorf("incomplete upstream configuration: set both %s and %s or neither",
			EnvRetroBaseURL, EnvRetroTokenFile)
	}

	var missing []string
	if cfg.Access.TeamDomain == "" {
		missing = append(missing, EnvAccessTeamDomain)
	}
	if cfg.Access.AUD == "" {
		missing = append(missing, EnvAccessAUD)
	}
	if len(cfg.Access.AllowedEmails) == 0 {
		missing = append(missing, EnvAccessAllowedEmails)
	}
	switch {
	case len(missing) == 0:
	case cfg.Profile == BoardProfile:
		return Config{}, fmt.Errorf("board requires all Cloudflare Access settings: missing %s", strings.Join(missing, ", "))
	case len(missing) < 3:
		return Config{}, fmt.Errorf("incomplete Access configuration: %s not set; set all of %s, %s and %s or none (none only with --dev)",
			strings.Join(missing, ", "), EnvAccessTeamDomain, EnvAccessAUD, EnvAccessAllowedEmails)
	case !cfg.Dev:
		return Config{}, fmt.Errorf("Access configuration is required: set %s, %s and %s (or run with --dev for local testing)",
			EnvAccessTeamDomain, EnvAccessAUD, EnvAccessAllowedEmails)
	}
	return cfg, nil
}

func splitList(s string) []string {
	var out []string
	for _, part := range strings.Split(s, ",") {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func splitHostPort(addr string) (string, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "", fmt.Errorf("listen address must be HOST:PORT")
	}
	if n, perr := strconv.Atoi(port); perr != nil || n < 0 || n > 65535 {
		return "", fmt.Errorf("listen address has an invalid port")
	}
	return host, nil
}

// checkLoopback accepts only "localhost" or a loopback IP literal. An empty
// host (":8820") and "0.0.0.0" bind every interface and are refused.
func checkLoopback(addr string) error {
	host, err := splitHostPort(addr)
	if err != nil {
		return err
	}
	if host == "localhost" {
		return nil
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return nil
	}
	return fmt.Errorf("listen address must be loopback (127.0.0.1, [::1] or localhost), got a non-loopback host")
}

// checkMetricsAddr accepts only an IP literal that is loopback, with a port.
// "localhost", an empty host and any other address are refused: the metrics
// listener has no authentication, so it must not be reachable from outside
// the host.
func checkMetricsAddr(addr string) error {
	host, err := splitHostPort(addr)
	if err != nil {
		return fmt.Errorf("%s: %w", EnvMetricsAddr, err)
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("%s must be a loopback IP literal (127.0.0.1 or ::1) with a port; the metrics listener has no authentication", EnvMetricsAddr)
	}
	return nil
}
