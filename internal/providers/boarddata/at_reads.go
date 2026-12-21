package boarddata

import (
	"context"
	"errors"
	"math/big"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

// The moved auto_trader reads use one read-only REPEATABLE READ transaction
// per request with a bounded statement budget (hk 9592). Every query below is
// schema-qualified and uses only tables the board reader was granted.
const (
	atReadStatementTimeout = "1500ms"
	atPlanDefaultBudget    = "1500000"
)

func (p *Postgres) readAT(ctx context.Context, fn func(context.Context, pgx.Tx) error) error {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	tx, err := p.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, "SET LOCAL statement_timeout = '"+atReadStatementTimeout+"'"); err != nil {
		return err
	}
	if err := fn(ctx, tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func atTimedOut(ctx context.Context, err error) bool {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return true
	}
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "57014"
}

func atCanceled(ctx context.Context, err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled)
}

func scoringReadError(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	var call *autotrader.CallError
	if errors.As(err, &call) {
		return err
	}
	if atTimedOut(ctx, err) {
		return &autotrader.CallError{Code: autotrader.ErrorCodeTimeout}
	}
	if atCanceled(ctx, err) {
		return context.Canceled
	}
	return &autotrader.CallError{Code: autotrader.ErrorCodeUpstreamUnavailable}
}

func orderReadError(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	var refusal *autotrader.OrderRefusal
	if errors.As(err, &refusal) {
		return err
	}
	if atTimedOut(ctx, err) {
		return &autotrader.OrderRefusal{Code: "timeout"}
	}
	if atCanceled(ctx, err) {
		return context.Canceled
	}
	return &autotrader.OrderRefusal{Code: "upstream_unavailable"}
}

func strategyReadError(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	var refusal *autotrader.StrategyRefusal
	if errors.As(err, &refusal) {
		return err
	}
	if atTimedOut(ctx, err) {
		return &autotrader.StrategyRefusal{Code: "timeout"}
	}
	if atCanceled(ctx, err) {
		return context.Canceled
	}
	return &autotrader.StrategyRefusal{Code: "upstream_unavailable"}
}

func scoringValidationError() error {
	return &autotrader.CallError{Code: autotrader.ErrorCodeValidationError}
}

func scoringNotFoundError() error {
	return &autotrader.CallError{Code: autotrader.ErrorCodeFeatureOff, Status: http.StatusNotFound}
}

func orderSchemaMismatchError() error {
	return &autotrader.OrderRefusal{Code: "schema_mismatch", Status: http.StatusOK}
}

func orderValidationError() error {
	return &autotrader.OrderRefusal{Code: "validation_error"}
}

func strategySchemaMismatchError() error {
	return &autotrader.StrategyRefusal{Code: "schema_mismatch", Status: http.StatusOK}
}

// exactScore mirrors the HTTP projection's _exact_score: a rational whose
// denominator only has 2 and 5 factors becomes its exact decimal string; every
// other value (already decimal, or non-terminating rational) is unchanged.
func exactScore(value string) string {
	if !strings.Contains(value, "/") {
		return value
	}
	r, ok := new(big.Rat).SetString(value)
	if !ok {
		return value
	}
	den := new(big.Int).Set(r.Denom())
	two, five := big.NewInt(2), big.NewInt(5)
	a, b := 0, 0
	for {
		mod := new(big.Int).Mod(den, two)
		if mod.Sign() != 0 {
			break
		}
		den.Quo(den, two)
		a++
	}
	for {
		mod := new(big.Int).Mod(den, five)
		if mod.Sign() != 0 {
			break
		}
		den.Quo(den, five)
		b++
	}
	if den.Cmp(big.NewInt(1)) != 0 {
		return value
	}
	scale := a
	if b > scale {
		scale = b
	}
	ten := big.NewInt(10)
	pow := new(big.Int).Exp(ten, big.NewInt(int64(scale)), nil)
	num := new(big.Int).Mul(r.Num(), pow)
	num.Quo(num, r.Denom())
	neg := num.Sign() < 0
	if neg {
		num.Neg(num)
	}
	digits := num.String()
	if scale == 0 {
		if neg {
			return "-" + digits
		}
		return digits
	}
	if len(digits) <= scale {
		digits = strings.Repeat("0", scale-len(digits)+1) + digits
	}
	intPart, frac := digits[:len(digits)-scale], digits[len(digits)-scale:]
	frac = strings.TrimRight(frac, "0")
	out := intPart
	if frac != "" {
		out += "." + frac
	}
	if neg {
		out = "-" + out
	}
	return out
}

// normalizeDecimal mirrors v2.plain: PostgreSQL numeric text stripped of
// trailing fractional zeros (and the dot) so it reads as an exact decimal
// without padding or exponent.
func normalizeDecimal(raw string) string {
	dot := strings.IndexByte(raw, '.')
	if dot < 0 {
		return raw
	}
	integer, frac := raw[:dot], strings.TrimRight(raw[dot+1:], "0")
	if frac == "" {
		return integer
	}
	return integer + "." + frac
}

func plainPtr(raw *string) *string {
	if raw == nil {
		return nil
	}
	value := normalizeDecimal(*raw)
	return &value
}

func plainValue(raw *string) string {
	if raw == nil {
		return ""
	}
	return normalizeDecimal(*raw)
}

func pyTime(t time.Time) string {
	t = t.UTC()
	if t.Nanosecond() < 1000 {
		return t.Format("2006-01-02T15:04:05+00:00")
	}
	return t.Format("2006-01-02T15:04:05.000000+00:00")
}

func pyZTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339Nano)
}

func pyTimePtr(t *time.Time) *string {
	if t == nil {
		return nil
	}
	value := pyTime(*t)
	return &value
}

func pyDate(t time.Time) string { return t.Format("2006-01-02") }

func derefString(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func nonEmpty(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}
