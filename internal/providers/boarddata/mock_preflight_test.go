package boarddata

import (
	"context"
	"errors"
	"maps"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestCheckMockReadsColumnGrants(t *testing.T) {
	orders := strings.Fields("id strategy_id venue account_ref episode_id symbol side qty notional client_order_id broker_order_id status opened_at closed_at entry_price exit_price realized_pnl meta")
	candidates := strings.Fields("account_ref candidate_key symbol active payload")

	for _, fullGrant := range []bool{false, true} {
		name := "one column per table"
		if fullGrant {
			name = "full grants"
		}
		t.Run(name, func(t *testing.T) {
			var projections [][]string
			exec := func(_ context.Context, query string, args ...any) (pgconn.CommandTag, error) {
				projection, from, ok := strings.Cut(strings.TrimPrefix(query, "SELECT "), " FROM ")
				if !ok || !strings.HasPrefix(query, "SELECT ") || len(args) != 0 {
					t.Fatalf("unexpected probe: %q", query)
				}
				var allowed string
				switch from {
				case "review.mock_strategy_orders o LIMIT 0":
					allowed = "id"
				case "review.zone_ladder_mock_candidates c LIMIT 0":
					allowed = "account_ref"
				default:
					t.Fatalf("expected a zero-row probe for a mock source, got %q", query)
				}
				var columns []string
				for _, expression := range strings.Split(projection, ",") {
					_, column, _ := strings.Cut(strings.TrimSpace(expression), ".")
					column, _, _ = strings.Cut(column, "::")
					columns = append(columns, column)
				}
				if len(columns) > 1 {
					projections = append(projections, columns)
				}
				for _, column := range columns {
					if !fullGrant && column != allowed {
						return pgconn.CommandTag{}, &pgconn.PgError{Code: "42501", Message: "permission denied for table"}
					}
				}
				return pgconn.NewCommandTag("SELECT 0"), nil
			}

			err := checkMockReads(context.Background(), exec)
			if !reflect.DeepEqual(projections, [][]string{orders, candidates}) {
				t.Fatalf("probe projections = %v, want %v and %v", projections, orders, candidates)
			}
			if fullGrant {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			want := "review.mock_strategy_orders: SELECT denied for " + strings.Join(orders[1:], ", ") +
				"\nreview.zone_ladder_mock_candidates: SELECT denied for " + strings.Join(candidates[1:], ", ")
			if err == nil || err.Error() != want {
				t.Fatalf("partial login: got %v, want %q", err, want)
			}
		})
	}
}

// Include columns referenced outside the SELECT lists, such as join keys
// and aggregate filters, when checking the production column inventory.
func TestMockReadProbesCoverProductionQueries(t *testing.T) {
	ctx := context.Background()
	tx := &mockSQLCapture{}
	strategy, venue := "strategy", "venue"
	_, _ = readOrders(ctx, tx, &strategy, &venue, true)
	_, _ = readCandidates(ctx, tx, true)
	_, _ = readExperimentHeaders(ctx, tx, &strategy)
	_, _ = readOrdersForGroups(ctx, tx, []experimentGroupHeader{{strategyID: strategy, venue: venue}})

	refs := regexp.MustCompile(`\b[oc]\.[a-z_][a-z_0-9]*\b`)
	columns := func(queries []string) map[string]bool {
		out := make(map[string]bool)
		for _, query := range queries {
			for _, ref := range refs.FindAllString(query, -1) {
				out[ref] = true
			}
		}
		return out
	}

	var probes []string
	err := checkMockReads(ctx, func(_ context.Context, query string, _ ...any) (pgconn.CommandTag, error) {
		probes = append(probes, query)
		return pgconn.NewCommandTag("SELECT 0"), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	production, checked := columns(tx.queries), columns(probes)
	if !maps.Equal(production, checked) {
		t.Fatalf("production references = %v, probe references = %v", production, checked)
	}
}

type mockSQLCapture struct {
	pgx.Tx
	queries []string
}

func (tx *mockSQLCapture) Query(_ context.Context, query string, _ ...any) (pgx.Rows, error) {
	tx.queries = append(tx.queries, query)
	return nil, errors.New("query captured")
}
