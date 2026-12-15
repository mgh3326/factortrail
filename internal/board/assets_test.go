package board

import (
	"net/http"
	"os"
	"regexp"
	"strings"
	"testing"
)

// A versioned asset may be cached for a year, by the browser only. Any other
// request, an unversioned or stale URL included, keeps the board's no-store.
func TestStaticAssetsAreCachedLongOnlyWhenVersioned(t *testing.T) {
	h, err := New(&fixture{})
	if err != nil {
		t.Fatal(err)
	}
	const long = "private, max-age=31536000, immutable"
	for _, tc := range []struct {
		name, path, cache string
	}{
		{"chart.js versioned", assetURL("chart.js"), long},
		{"chart.js unversioned", "/assets/chart.js", "no-store"},
		{"chart.js stale version", "/assets/chart.js?v=000000000000", "no-store"},
		{"app.css versioned", assetURL("app.css"), long},
	} {
		w := httptestGet(h, tc.path)
		if w.Code != http.StatusOK {
			t.Errorf("%s: GET %s = %d, want 200", tc.name, tc.path, w.Code)
		}
		if got := w.Header().Get("Cache-Control"); got != tc.cache {
			t.Errorf("%s: Cache-Control = %q, want %q", tc.name, got, tc.cache)
		}
		if w.Header().Get("Content-Type") == "" {
			t.Errorf("%s: no Content-Type", tc.name)
		}
	}
}

// Every asset a template links goes through the asset func, and every name it
// names is a served file, so no page can point at a path the server lacks.
func TestTemplatesLinkOnlyServedAssetsThroughTheVersionFunc(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	use := regexp.MustCompile(`\{\{asset "([^"]+)"\}\}`)
	bare := regexp.MustCompile(`"/assets/`)
	linked := 0
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".html") {
			continue
		}
		src, err := os.ReadFile(entry.Name())
		if err != nil {
			t.Fatal(err)
		}
		if bare.Match(src) {
			t.Errorf("%s links /assets/ directly; use the asset func", entry.Name())
		}
		for _, m := range use.FindAllStringSubmatch(string(src), -1) {
			linked++
			if _, ok := assetTypes[m[1]]; !ok {
				t.Errorf("%s links unknown asset %q", entry.Name(), m[1])
			}
		}
	}
	if linked == 0 {
		t.Fatal("no template links an asset through the asset func")
	}
}

func TestAssetURLCarriesTheContentHash(t *testing.T) {
	got := assetURL("chart.js")
	if !regexp.MustCompile(`^/assets/chart\.js\?v=[0-9a-f]{12}$`).MatchString(got) {
		t.Errorf("assetURL(chart.js) = %q", got)
	}
}

func TestHiddenPracticeRowsAreRemovedFromLayout(t *testing.T) {
	body := request(t, handlerFor(t, &fixture{}), "GET", "/assets/app.css", false, 200)
	requireText(t, body, ".chart-pos-row[hidden] { display: none; }")
}
