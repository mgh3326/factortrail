package boarddata

import (
	"context"
	"errors"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mgh3326/factortrail/internal/getbars"
)

type getBarsSQLCapture struct{ mockSQLCapture }

func (tx *getBarsSQLCapture) QueryRow(_ context.Context, query string, _ ...any) pgx.Row {
	tx.queries = append(tx.queries, query)
	return errRow{errors.New("query captured")}
}

type errRow struct{ err error }

func (row errRow) Scan(...any) error { return row.err }

// The probes must name exactly the relations and columns the get_bars reads
// use: a missing one lets a missing grant through, an extra one refuses a
// column-granted login that can serve every read.
func TestGetBarsProbesMatchProductionQueries(t *testing.T) {
	ctx := context.Background()
	tx := &getBarsSQLCapture{}
	for _, market := range []string{"kr", "us", "crypto"} {
		q := getbars.StoreQuery{Market: market}
		_, _ = readGetBarsDaily(ctx, tx, q)
		_, _ = readGetBarsMinutes(ctx, tx, q)
		_, _ = readGetBarsEarliest(ctx, tx, market, "symbol")
		_, _ = readGetBarsCoverage(ctx, tx, q)
	}

	source := regexp.MustCompile(`(?:FROM|JOIN)\s+((?:public|research)\.\w+)(?:\s+AS\s+(\w+))?`)
	noise := regexp.MustCompile(`'[^']*'|\$\d+|::\w+|(?:public|research)\.\w+`)
	word := regexp.MustCompile(`(?:\b([a-z])\.)?\b([A-Za-z_]+)\b`)
	// Keywords are written in upper case; these are the lower-case non-columns.
	noncolumns := strings.Fields("unnest range_agg tstzrange lower upper segments segment")

	used := map[string]map[string]bool{}
	for _, query := range tx.queries {
		aliases := map[string]string{}
		var relations []string
		for _, m := range source.FindAllStringSubmatch(query, -1) {
			relations = append(relations, m[1])
			if m[2] != "" {
				aliases[m[2]] = m[1]
			}
		}
		for _, m := range word.FindAllStringSubmatch(noise.ReplaceAllString(query, " "), -1) {
			alias, name := m[1], m[2]
			if alias == "" && (name == strings.ToUpper(name) || slices.Contains(noncolumns, name) || aliases[name] != "") {
				continue
			}
			relation := aliases[alias]
			if alias == "" && len(relations) == 1 {
				relation = relations[0]
			}
			if relation == "" {
				t.Fatalf("cannot attribute %q in %s", name, query)
			}
			if used[relation] == nil {
				used[relation] = map[string]bool{}
			}
			used[relation][name] = true
		}
	}

	probed := map[string]map[string]bool{}
	for _, probe := range getBarsProbes {
		probed[probe.relation] = map[string]bool{}
		for _, column := range strings.Split(probe.columns, ",") {
			probed[probe.relation][strings.TrimSpace(column)] = true
		}
	}
	if len(probed) != len(getBarsProbes) {
		t.Fatalf("a relation is probed twice: %v", getBarsProbes)
	}
	if !reflect.DeepEqual(used, probed) {
		for relation := range maps.Keys(used) {
			t.Logf("%s: used %v probed %v", relation, slices.Sorted(maps.Keys(used[relation])), slices.Sorted(maps.Keys(probed[relation])))
		}
		t.Fatalf("relations used = %v, probed = %v", slices.Sorted(maps.Keys(used)), slices.Sorted(maps.Keys(probed)))
	}
}

func TestGetBarsReadCheckReasons(t *testing.T) {
	pgErr := func(code string) error { return &pgconn.PgError{Code: code, Message: "secret login and database"} }
	for _, tc := range []struct {
		name            string
		denied          string
		schemaErr, read error
		want            string
	}{
		{name: "allowed"},
		{name: "research usage", denied: "research", want: "get_bars read check failed: schema_usage_denied (research)"},
		{name: "absent schema", schemaErr: pgErr("3F000"), want: "get_bars read check failed: missing_relation (public)"},
		{name: "lost connection", schemaErr: errors.New("secret host"), want: "get_bars read check failed: connect (public)"},
		{name: "denied", read: pgErr("42501"), want: "get_bars read check failed: select_denied (public.kr_candles_1d)"},
		{name: "absent table", read: pgErr("42P01"), want: "get_bars read check failed: missing_relation (public.kr_candles_1d)"},
		{name: "absent column", read: pgErr("42703"), want: "get_bars read check failed: missing_relation (public.kr_candles_1d)"},
		{name: "statement timeout", read: pgErr("57014"), want: "get_bars read check failed: connect (public.kr_candles_1d)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var probes []string
			err := checkGetBarsReads(context.Background(),
				func(_ context.Context, query string, _ ...any) pgx.Row {
					if tc.schemaErr != nil {
						return errRow{tc.schemaErr}
					}
					return schemaUsageRow(tc.denied == "" || !strings.Contains(query, "'"+tc.denied+"'"))
				},
				func(_ context.Context, query string, _ ...any) (pgconn.CommandTag, error) {
					probes = append(probes, query)
					return pgconn.NewCommandTag("SELECT 0"), tc.read
				})
			if tc.want == "" {
				if err != nil || len(probes) != len(getBarsProbes) {
					t.Fatalf("err = %v, probes = %d, want one per relation (%d)", err, len(probes), len(getBarsProbes))
				}
				for _, probe := range probes {
					if !strings.HasSuffix(probe, " LIMIT 0") {
						t.Fatalf("probe reads rows: %s", probe)
					}
				}
				return
			}
			var failed *ReadCheckError
			if !errors.As(err, &failed) || err.Error() != tc.want {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

type cryptoQueryCapture struct {
	pgx.Tx
	query string
	args  []any
}

func (tx *cryptoQueryCapture) Query(_ context.Context, query string, args ...any) (pgx.Rows, error) {
	tx.query, tx.args = query, args
	return nil, errors.New("query captured")
}

func TestCryptoBarQueriesBindUpbitOnlyBeforeTheCap(t *testing.T) {
	for _, tf := range []string{"1d", "1m"} {
		for _, upbitOnly := range []bool{false, true} {
			tx := &cryptoQueryCapture{}
			q := getbars.StoreQuery{Market: "crypto", TF: tf, UpbitOnly: upbitOnly}
			if tf == "1d" {
				_, _ = readGetBarsDaily(context.Background(), tx, q)
			} else {
				_, _ = readGetBarsMinutes(context.Background(), tx, q)
			}
			predicate := strings.Index(tx.query, "NOT $5::boolean OR i.venue = 'upbit'")
			if len(tx.args) != 5 || tx.args[4] != upbitOnly || predicate < 0 || predicate > strings.Index(tx.query, "LIMIT $4") {
				t.Fatalf("%s upbitOnly=%v: query %s args %v", tf, upbitOnly, tx.query, tx.args)
			}
		}
	}
}
