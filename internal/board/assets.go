package board

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
)

// assetTypes lists the embedded static files the pages link, with their
// content types. A page links each one through the asset template func, which
// adds the content hash as ?v=, so a changed file gets a new URL.
var assetTypes = map[string]string{
	"app.css":               "text/css; charset=utf-8",
	"quiz.css":              "text/css; charset=utf-8",
	"run-notice.js":         "text/javascript; charset=utf-8",
	"latest-refresh.js":     "text/javascript; charset=utf-8",
	"kr-research.js":        "text/javascript; charset=utf-8",
	"htmx.min.js":           "text/javascript; charset=utf-8",
	"list-risk-reward.js":   "text/javascript; charset=utf-8",
	"journal-calculator.js": "text/javascript; charset=utf-8",
	"journal.js":            "text/javascript; charset=utf-8",
	"chart.js":              "text/javascript; charset=utf-8",
	"quiz-chart.js":         "text/javascript; charset=utf-8",
	"quiz-answer.js":        "text/javascript; charset=utf-8",
	"quiz-list.js":          "text/javascript; charset=utf-8",
	"lightweight-charts.standalone.production.js": "text/javascript; charset=utf-8",
}

// assetVersion is the first 12 hex digits of each asset's SHA-256.
var assetVersion = func() map[string]string {
	versions := make(map[string]string, len(assetTypes))
	for name := range assetTypes {
		content, err := files.ReadFile("assets/" + name)
		if err != nil {
			panic("board asset missing from embed: " + name)
		}
		sum := sha256.Sum256(content)
		versions[name] = hex.EncodeToString(sum[:])[:12]
	}
	return versions
}()

// assetURL is the versioned path of a static file, for the asset template func.
func assetURL(name string) string {
	v, ok := assetVersion[name]
	if !ok {
		return "/assets/" + name
	}
	return "/assets/" + name + "?v=" + v
}

// mountAssets serves the static files. A request whose v matches the content
// hash may be cached for a year, and only by the browser: the board sits behind
// operator access, so a shared cache must not keep the response. Any other
// request keeps the board's no-store header.
func mountAssets(mux *http.ServeMux) error {
	for name, contentType := range assetTypes {
		content, err := files.ReadFile("assets/" + name)
		if err != nil {
			return err
		}
		version := assetVersion[name]
		mux.HandleFunc("GET /assets/"+name, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", contentType)
			if r.URL.Query().Get("v") == version {
				w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
			}
			if r.Method == http.MethodGet {
				_, _ = w.Write(content)
			}
		})
	}
	return nil
}
