package predictions

import (
	"context"
	"fmt"
	"math"

	"github.com/jackc/pgx/v5"
)

// CriterionRef names the criterion version a practice plan or journal entry
// followed. The zero value means none was recorded.
type CriterionRef struct {
	Key     string `json:"key"`
	Version int    `json:"version"`
}

func (r CriterionRef) IsZero() bool { return r == CriterionRef{} }

// Validate accepts no reference, or a key together with a version. Whether that
// version is saved is checked by the database at insert.
func (r CriterionRef) Validate() error {
	if r.IsZero() || (criterionKeyPattern.MatchString(r.Key) && r.Version > 0 && int64(r.Version) <= math.MaxInt32) {
		return nil
	}
	return invalid("a criterion reference is a criterion key and a version from 1")
}

// columns are the insert columns, placeholders and arguments of a reference,
// after n arguments already used. No reference adds nothing, so a row without
// one is written the same on a schema that has not run 0025.
func (r CriterionRef) columns(n int) (names, values string, args []any) {
	if r.IsZero() {
		return "", "", nil
	}
	return ", criterion_key, criterion_version", fmt.Sprintf(", $%d, $%d", n+1, n+2), []any{r.Key, r.Version}
}

// criterionRefColumns reads a row's reference through to_jsonb, so a schema
// that has not run 0025 still serves its rows.
func criterionRefColumns(table string) string {
	return `COALESCE(to_jsonb(` + table + `)->>'criterion_key', ''), COALESCE((to_jsonb(` + table + `)->>'criterion_version')::int, 0)`
}

// ListCriterionVersions returns every version of one criterion, or of all of
// them when key is empty, ordered by key and then version.
func (s *Store) ListCriterionVersions(ctx context.Context, key string) ([]CriterionVersion, error) {
	if key != "" && !criterionKeyPattern.MatchString(key) {
		return nil, CriterionInvalidArgument
	}
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	rows, err := s.pool.Query(ctx, `SELECT c.key, `+criterionColumns+`
		FROM factortrail.criteria c JOIN factortrail.criterion_versions v ON v.criterion_id = c.id
		WHERE $1 = '' OR c.key = $1 ORDER BY c.key, v.version`, key)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (v CriterionVersion, err error) {
		err = r.Scan(append([]any{&v.Key}, criterionScanFields(&v)...)...)
		return v, err
	})
}
