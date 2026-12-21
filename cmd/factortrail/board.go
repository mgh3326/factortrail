package main

import (
	"context"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/mgh3326/factortrail/internal/auth"
	"github.com/mgh3326/factortrail/internal/config"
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

// openBoardReaders gives the board and retro processes ownership of their
// optional readers.
// A db-mode direct auto_trader read needs only the PostgreSQL pool; the Redis
// reader stays owned by the full direct board reader configuration.
// Retro opens the shared pool only in db mode so the HTTP rollback can recover
// even when the DSN is malformed or unreachable, and keeps its static health
// handler: a missing mock review grant is a per-source unknown, not process
// health.
func openBoardReaders(ctx context.Context, cfg config.Config) (http.HandlerFunc, func(), *boarddata.Postgres, error) {
	if cfg.Profile != config.BoardProfile {
		if !retroMockDBEnabled(cfg) || cfg.BoardData.PostgresDSN == "" {
			return health, func() {}, nil, nil
		}
		db, err := boarddata.OpenPostgres(ctx, cfg.BoardData.PostgresDSN)
		if err != nil {
			return nil, nil, nil, err
		}
		return health, db.Close, db, nil
	}
	if cfg.BoardData.PostgresDSN == "" && !cfg.BoardData.Configured() {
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
	postgresCheck := func(context.Context) error { return nil }
	if db != nil {
		postgresCheck = db.Check
	}
	redisCheck := func(context.Context) error { return nil }
	if cache != nil {
		redisCheck = cache.Check
	}
	return boardDataHealth(postgresCheck, redisCheck), closeReaders, db, nil
}

// retroMockDBEnabled reports whether retro mock tools were explicitly
// activated on PostgreSQL with FACTORTRAIL_AUTOTRADER_READS=db. An unset
// switch follows the board PostgreSQL default for direct board reads but keeps
// retro mock tools on the AT HTTP upstream until activation is deliberate.
func retroMockDBEnabled(cfg config.Config) bool {
	return cfg.Profile == "retro" && cfg.AutoTraderReadsExplicit && cfg.AutoTraderReads == "db"
}

// retroMockDBPreflight reports whether the retro profile has a DSN whose
// runtime login should be checked before explicit activation. It deliberately
// does not depend on FACTORTRAIL_AUTOTRADER_READS: pre-activation environments
// still have the switch unset or set to http.
func retroMockDBPreflight(cfg config.Config) bool {
	return cfg.Profile == "retro" && cfg.BoardData.PostgresDSN != ""
}

// verifyMockReads is a package hook so preflight tests can fail without a
// database; production calls Postgres.CheckMockReads.
var verifyMockReads = func(ctx context.Context, db *boarddata.Postgres) error {
	return db.CheckMockReads(ctx)
}

var openPostgresForPreflight = boarddata.OpenPostgres

// preflightMockReads is the DB activation preflight: it verifies the runtime
// login can read both review tables before the retro db-mode mock routes are
// activated. Startup and /healthz do not call it.
func preflightMockReads(ctx context.Context, cfg config.Config) error {
	if !retroMockDBPreflight(cfg) {
		return nil
	}
	db, err := openPostgresForPreflight(ctx, cfg.BoardData.PostgresDSN)
	if err != nil {
		return err
	}
	defer db.Close()
	return verifyMockReads(ctx, db)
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
