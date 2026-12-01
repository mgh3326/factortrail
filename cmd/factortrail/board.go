package main

import (
	"net/http"
	"regexp"
	"strings"

	"github.com/mgh3326/factortrail/internal/auth"
)

var boardPublicHost = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?(:[0-9]{1,5})?$`)

func boardRoutes(handler http.Handler, verifier *auth.Verifier, publicHost string) http.Handler {
	gated := verifier.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if publicHost != "" && (!boardPublicHost.MatchString(r.Host) || !strings.EqualFold(publicHost, r.Host)) {
			http.Error(w, "Forbidden: unexpected Host", http.StatusForbidden)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
			health(w, r)
			return
		}
		gated.ServeHTTP(w, r)
	})
}

func health(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
}
