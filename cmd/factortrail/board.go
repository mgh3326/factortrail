package main

import (
	"context"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/mgh3326/factortrail/internal/auth"
	"github.com/mgh3326/factortrail/internal/config"
	"github.com/mgh3326/factortrail/internal/criterionresults"
	"github.com/mgh3326/factortrail/internal/observe"
	"github.com/mgh3326/factortrail/internal/providers/boarddata"
)

var boardPublicHost = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?(:[0-9]{1,5})?$`)

func boardRoutes(handler http.Handler, verifier *auth.Verifier, publicHost string, boardHealth http.HandlerFunc) http.Handler {
	gated := verifier.RequireRead(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The assertion has passed: the auth stage opened by the caller ends here,
		// before the board runs, so its time excludes the render.
		observe.StageFrom(r.Context()).End()
		if publicHost != "" && (!boardPublicHost.MatchString(r.Host) || !strings.EqualFold(publicHost, r.Host)) {
			http.Error(w, "Forbidden: unexpected Host", http.StatusForbidden)
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/events" {
			identity, ok := auth.IdentityFrom(r.Context())
			if !ok || !time.Now().Before(identity.ExpiresAt) {
				w.Header().Set("Cache-Control", "no-store")
				http.Error(w, "Unauthorized", http.StatusUnauthorized)
				return
			}
			ctx, cancel := context.WithDeadline(r.Context(), identity.ExpiresAt)
			defer cancel()
			r = r.WithContext(ctx)
		}
		handler.ServeHTTP(w, r)
	}))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
			boardHealth(w, r)
			return
		}
		// Auth runs outside the board, in Require. Its stage ends when Require
		// hands the request on, or here when Require rejects it.
		ctx, auth := observe.Start(r.Context(), observe.StageAuth)
		defer auth.End()
		gated.ServeHTTP(w, r.WithContext(ctx))
	})
}

// withBoardMCP serves /mcp beside the board routes. /mcp takes the operator's
// Access identity only: Require refuses a service-token assertion, which the
// board's own read routes admit for GET and HEAD. Every other path, /healthz
// included, goes to routes unchanged.
func withBoardMCP(routes, mcpHandler http.Handler, verifier *auth.Verifier) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/mcp", verifier.Require(mcpHandler))
	mux.Handle("/", routes)
	return mux
}

func health(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
}

// openBoardReaders gives the board process ownership of its optional readers.
// A db-mode direct auto_trader read needs only the PostgreSQL pool; the Redis
// reader stays owned by the full direct board reader configuration.
func openBoardReaders(ctx context.Context, cfg config.Config) (http.HandlerFunc, func(), *boarddata.Postgres, error) {
	if cfg.Profile != config.BoardProfile || (cfg.BoardData.PostgresDSN == "" && !cfg.BoardData.Configured()) {
		return health, func() {}, nil, nil
	}
	d := cfg.BoardData
	var cache *boarddata.Redis
	var db *boarddata.Postgres
	if d.PostgresDSN != "" {
		var err error
		db, err = boarddata.OpenPostgres(ctx, d.PostgresDSN)
		if err != nil {
			return nil, nil, nil, err
		}
	}
	postgresCheck := func(context.Context) error { return nil }
	if db != nil {
		var err error
		postgresCheck, err = boardPostgresChecks(ctx, cfg, db.Check, db.CheckUpbitGetBarsReads)
		if err != nil {
			db.Close()
			return nil, nil, nil, err
		}
	}
	if d.Configured() {
		var err error
		cache, err = boarddata.NewRedis(d.RedisDSN, d.StreamPrefix, d.KeyPrefix)
		if err != nil {
			if db != nil {
				db.Close()
			}
			return nil, nil, nil, err
		}
	}
	closeReaders := func() {
		if db != nil {
			db.Close()
		}
		if cache != nil {
			cache.Close()
		}
	}
	redisCheck := func(context.Context) error { return nil }
	if cache != nil {
		redisCheck = cache.Check
	}
	return boardDataHealth(postgresCheck, redisCheck), closeReaders, db, nil
}

// boardPostgresChecks uses the same board pool for startup and readiness.
func boardPostgresChecks(ctx context.Context, cfg config.Config, ping, upbitCheck func(context.Context) error) (func(context.Context) error, error) {
	if cfg.AutoTraderReads != "db" || cfg.PredictionsDSN == "" || cfg.ChartAPI.URL != "" {
		return ping, nil
	}
	if err := upbitCheck(ctx); err != nil {
		return nil, err
	}
	return func(ctx context.Context) error {
		if err := ping(ctx); err != nil {
			return err
		}
		return upbitCheck(ctx)
	}, nil
}

// checkBoardMockReads reports the startup probe without changing readiness or source selection.
func checkBoardMockReads(ctx context.Context, check func(context.Context) error, log *slog.Logger, reports *observe.Errors) {
	if err := check(ctx); err != nil {
		log.WarnContext(ctx, "board mock read check failed", "error", err.Error())
		reports.CaptureError(nil, err, map[string]string{"component": "board_mock_read_startup"})
	}
}

// criterionMock is criterion_results' source of mock round trips in both
// profiles: what mockBackendFor gives the two mock tools, else the AT upstream,
// which is nil when none is configured.
func criterionMock(cfg config.Config, db *boarddata.Postgres, upstream criterionresults.MockSource) criterionresults.MockSource {
	if selected := mockBackendFor(cfg, db); selected != nil {
		return selected
	}
	return upstream
}

func boardDataHealth(postgres, redis func(context.Context) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		if postgres(ctx) != nil || redis(ctx) != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	}
}
