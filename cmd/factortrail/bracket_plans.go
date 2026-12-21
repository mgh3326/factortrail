package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"net/http"
	"time"

	"github.com/mgh3326/factortrail/internal/bracketplans"
	"github.com/mgh3326/factortrail/internal/config"
)

type bracketPlanReader interface {
	ListBracketPlans(context.Context, string, time.Time) ([]bracketplans.Plan, error)
}

type bracketPlansResponse struct {
	SchemaVersion string              `json:"schema_version"`
	ReadAt        time.Time           `json:"read_at"`
	Plans         []bracketplans.Plan `json:"plans"`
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

		query := r.URL.Query()
		account := query.Get("account")
		if len(query["account"]) != 1 || len(query["state"]) != 1 ||
			query.Get("state") != bracketplans.Approved || !bracketplans.ValidAccount(account) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if reader == nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		plans, err := reader.ListBracketPlans(r.Context(), account, time.Now().UTC())
		if err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		out := bracketPlansResponse{
			SchemaVersion: bracketplans.SchemaVersion, ReadAt: time.Now().UTC(),
			Plans: make([]bracketplans.Plan, 0, len(plans)),
		}
		for _, p := range plans {
			if p.Account != account || !out.ReadAt.Before(p.ValidUntil) {
				continue
			}
			if p.State == bracketplans.Approved && p.Approval != nil && p.Approval.PlanVersion == p.Version {
				out.Plans = append(out.Plans, p)
			} else if account == bracketplans.MockAccount && p.State == bracketplans.Draft && p.Approval == nil {
				out.Plans = append(out.Plans, p)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(out)
	})
}
