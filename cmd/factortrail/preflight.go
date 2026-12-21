package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/mgh3326/factortrail/internal/config"
	"github.com/mgh3326/factortrail/internal/providers/boarddata"
)

func preflight(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	const usage = "usage: factortrail preflight (needs " + config.EnvBoardPostgresDSN + ")"
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
		fmt.Fprintln(stdout, usage)
		return 0
	}
	dsn := strings.TrimSpace(getenv(config.EnvBoardPostgresDSN))
	if len(args) != 0 || dsn == "" {
		fmt.Fprintln(stderr, usage)
		return 2
	}

	db, err := boarddata.OpenPostgres(ctx, dsn)
	if err != nil {
		fmt.Fprintf(stderr, "factortrail: preflight: %v\n", err)
		return 2
	}
	defer db.Close()
	if err := db.CheckMockReads(ctx); err != nil {
		fmt.Fprintf(stderr, "factortrail: preflight: %v\n", err)
		return 1
	}
	fmt.Fprintln(stdout, "preflight ok")
	return 0
}

func mockReadHealth(check func(context.Context) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if check(r.Context()) != nil {
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		health(w, r)
	}
}
