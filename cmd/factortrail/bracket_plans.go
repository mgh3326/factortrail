package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/mgh3326/factortrail/internal/bracketplans"
	"github.com/mgh3326/factortrail/internal/config"
)

type bracketPlanReader interface {
	ListExecutableBracketPlans(context.Context, string, string, int, time.Time) ([]bracketplans.Plan, error)
}

type bracketPlansResponse struct {
	SchemaVersion string              `json:"schema_version"`
	ReadAt        time.Time           `json:"read_at"`
	Plans         []bracketplans.Plan `json:"plans"`
	NextCursor    *string             `json:"next_cursor"`
}

// withBracketPlansAPI routes machine reads before the operator Access middleware.
func withBracketPlansAPI(next http.Handler, cfg config.Config, reader bracketPlanReader) http.Handler {
	const path = "/api/bracket-plans"
	tokenHash := sha256.Sum256([]byte(cfg.BracketPlansToken))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != path {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		if !cfg.BracketPlansAPIEnabled {
			http.NotFound(w, r)
			return
		}
		if cfg.BracketPlansToken == "" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		tokens := r.Header.Values("X-Bracket-Plans-Token")
		if len(tokens) != 1 {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		providedHash := sha256.Sum256([]byte(tokens[0]))
		if subtle.ConstantTimeCompare(tokenHash[:], providedHash[:]) != 1 {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}

		query, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		account := query.Get("account")
		if len(query["account"]) != 1 || len(query["state"]) != 1 ||
			query.Get("state") != bracketplans.Approved || !bracketplans.ValidAccount(account) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		const defaultLimit, maxLimit = 200, 500
		limit := defaultLimit
		if limits, present := query["limit"]; present {
			var err error
			limit, err = strconv.Atoi(limits[0])
			if len(limits) != 1 || err != nil || limit < 1 || limit > maxLimit {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
		}
		cursor := query.Get("cursor")
		if cursors, present := query["cursor"]; present {
			id, err := uuid.Parse(cursor)
			if len(cursors) != 1 || err != nil || id == uuid.Nil || id.String() != cursor {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
		}
		if reader == nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		readAt := time.Now().UTC()
		plans, err := reader.ListExecutableBracketPlans(r.Context(), account, cursor, limit+1, readAt)
		if err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if plans == nil {
			plans = []bracketplans.Plan{}
		}
		out := bracketPlansResponse{SchemaVersion: bracketplans.SchemaVersion, ReadAt: readAt, Plans: plans}
		if len(plans) > limit {
			out.Plans = plans[:limit]
			out.NextCursor = &out.Plans[limit-1].ID
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(out)
	})
}
