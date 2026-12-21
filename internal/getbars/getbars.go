// Package getbars serves retro/v1 get_bars without auto_trader: fillwire's
// chart API first where it covers the series, else direct Postgres reads and
// the same response envelope and aggregation rules as the AT reader.
package getbars

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"math/big"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
	"github.com/mgh3326/factortrail/internal/providers/chartapi"
)

const (
	defaultLimit    = 100
	maxLimit        = 500
	maxSpanDays     = 366
	maxSourceRows   = 5000
	minuteRowCap    = 60000
	timezoneName    = "KST"
	isoLayout       = "2006-01-02T15:04:05"
	dateLayout      = "2006-01-02"
	cursorOffsetMax = 999999999
)

var (
	kst        = time.FixedZone("KST", 9*60*60)
	eastern, _ = time.LoadLocation("America/New_York")

	tfAllowed   = map[string]bool{"1m": true, "5m": true, "15m": true, "60m": true, "1h": true, "4h": true, "1d": true}
	aggregated  = map[string]time.Duration{"15m": 15 * time.Minute, "1h": time.Hour, "4h": 4 * time.Hour}
	cryptoQuote = map[string]bool{"KRW": true, "BTC": true, "USDT": true, "USD": true}

	symbolRE     = regexp.MustCompile(`^[A-Za-z0-9_.:/\-]{1,32}$`)
	cryptoPairRE = regexp.MustCompile(`^[A-Z0-9]{2,10}-[A-Z0-9]{2,10}$`)
	krCodeRE     = regexp.MustCompile(`^[0-9A-Z]{6}$`)
	usPairRE     = regexp.MustCompile(`^([A-Z0-9]{2,10})[-/.]([A-Z0-9]{1,10})$`)
	cursorRE     = regexp.MustCompile(`^o([0-9]{1,9})-([0-9a-f]{8})$`)
)

// StoreQuery is one bounded read group. For TF "1d" it selects the daily
// table; for "1m" it selects the research minute table (also used by the
// 15m/1h/4h aggregation with its larger cap and load window).
type StoreQuery struct {
	Market, Symbol, TF string
	From, Until        time.Time
	Cap                int
	NeedEarliest       bool
	NeedCoverage       bool
	AsOf               time.Time
}

// ReadError is a failed database sub-read. Timeout is PostgreSQL
// query_canceled (statement_timeout) or a deadline.
type ReadError struct{ Timeout bool }

func (e *ReadError) Error() string {
	if e.Timeout {
		return "get_bars database read timed out"
	}
	return "get_bars database read failed"
}

// DailyBar is one stored daily candle row.
type DailyBar struct {
	Time   time.Time
	Venue  *string
	Open   *string
	High   *string
	Low    *string
	Close  *string
	Volume *string
	Source *string
}

// MinuteBar is one stored minute candle row. The kr/us evidence tables carry
// the research fields; crypto rows carry only the page receipt.
type MinuteBar struct {
	Time             time.Time
	Venue            *string
	SessionSegment   *string
	Open             *string
	High             *string
	Low              *string
	Close            *string
	Volume           *string
	Value            *string
	Source           *string
	RetrievedAt      *time.Time
	BatchID          *string
	RevisedAt        *time.Time
	KrxOfficialClose *string
	SourceEventAt    *time.Time
}

// CoverageRange is one [From, Until) upbit collection receipt range.
type CoverageRange struct{ From, Until time.Time }

// StoreData is one read snapshot's answers. Each error is nil when its read
// succeeded; a failed sub-read is an unknown, never zero data.
type StoreData struct {
	Daily       []DailyBar
	DailyErr    *ReadError
	Minutes     []MinuteBar
	MinutesErr  *ReadError
	Earliest    *time.Time
	EarliestErr *ReadError
	Coverage    []CoverageRange
	CoverageErr *ReadError
}

// Store is the direct Postgres read of get_bars.
type Store interface {
	ReadGetBars(context.Context, StoreQuery) (StoreData, error)
}

// ListingVenue resolves a US listing exchange for chart-api routing.
type ListingVenue interface {
	ReadListingVenue(context.Context, string) (string, error)
}

// Reader serves get_bars from the chart API and Postgres. Store, Chart and
// Listing may be nil; the reader falls back to the paths that are configured.
type Reader struct {
	Store   Store
	Listing ListingVenue
	Chart   chartapi.Source
	Now     func() time.Time
}

type request struct {
	symbol, market, normalized, currency, unit string
	tf                                         string
	from, to                                   time.Time
	explicitMarket                             bool
	limit                                      int
	cursor                                     *string
}

func validationError() error {
	return &autotrader.CallError{Code: autotrader.ErrorCodeValidationError}
}

func callError(err error) error {
	if err == nil {
		return nil
	}
	var readErr *ReadError
	if errors.As(err, &readErr) && readErr.Timeout {
		return &autotrader.CallError{Code: autotrader.ErrorCodeTimeout}
	}
	return &autotrader.CallError{Code: autotrader.ErrorCodeUpstreamUnavailable}
}

func iso(t time.Time) string {
	t = t.UTC()
	base := t.Format(isoLayout)
	micro := t.Nanosecond() / 1000
	if micro != 0 {
		base += "." + leftPad6(micro)
	}
	return base + "Z"
}

func leftPad6(v int) string {
	s := strconv.Itoa(v)
	return strings.Repeat("0", 6-len(s)) + s
}

func isoPtr(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return iso(t)
}

func dateText(t time.Time) string {
	return t.UTC().Format(dateLayout)
}

func dateComponents(t time.Time) (int, time.Month, int, bool) {
	if t.IsZero() {
		return 0, 0, 0, false
	}
	// openapi_types.Date formats its Time with DateFormat in that Time's own
	// location; board callers pass KST-midnight or cutoff instants in KST.
	y, m, d := t.Date()
	return y, m, d, true
}

func parseRequest(p *autotrader.GetBarsParams) (request, error) {
	if p == nil {
		return request{}, validationError()
	}
	if p.From.Time.IsZero() || p.To.Time.IsZero() {
		return request{}, validationError()
	}
	fy, fm, fd, ok := dateComponents(p.From.Time)
	if !ok {
		return request{}, validationError()
	}
	ty, tm, td, ok := dateComponents(p.To.Time)
	if !ok {
		return request{}, validationError()
	}
	from := time.Date(fy, fm, fd, 0, 0, 0, 0, time.UTC)
	to := time.Date(ty, tm, td, 0, 0, 0, 0, time.UTC)
	if to.Before(from) || int(to.Sub(from)/(24*time.Hour))+1 > maxSpanDays {
		return request{}, validationError()
	}
	tf := string(p.Tf)
	if !tfAllowed[tf] {
		return request{}, validationError()
	}
	limit := defaultLimit
	if p.Limit != nil {
		limit = *p.Limit
	}
	if limit < 1 || limit > maxLimit {
		return request{}, validationError()
	}
	rawSymbol := strings.TrimSpace(p.Symbol)
	if !symbolRE.MatchString(rawSymbol) {
		return request{}, validationError()
	}
	market := ""
	explicit := p.Market != nil
	if explicit {
		market = strings.ToLower(strings.TrimSpace(string(*p.Market)))
	}
	symbol := rawSymbol
	if explicit && market == "crypto" && !strings.Contains(symbol, "-") {
		symbol = "KRW-" + strings.ToUpper(symbol)
	}
	upper := strings.ToUpper(strings.TrimSpace(symbol))
	switch {
	case !explicit:
		switch {
		case cryptoPairRE.MatchString(upper):
			market = "crypto"
		case krCodeRE.MatchString(upper) && strings.ContainsAny(upper, "0123456789"):
			market = "kr"
		default:
			market = "us"
		}
	case market != "kr" && market != "us" && market != "crypto":
		return request{}, validationError()
	}
	hasDigit := strings.ContainsAny(upper, "0123456789")
	switch market {
	case "crypto":
		if !cryptoPairRE.MatchString(upper) {
			return request{}, validationError()
		}
	case "kr":
		if !(krCodeRE.MatchString(upper) && hasDigit) {
			return request{}, validationError()
		}
	case "us":
		pair := usPairRE.FindStringSubmatch(upper)
		cryptoPair := pair != nil && (cryptoQuote[pair[1]] || cryptoQuote[pair[2]] || len(pair[2]) >= 3)
		krSymbol := krCodeRE.MatchString(upper) && hasDigit
		if cryptoPair || krSymbol {
			return request{}, validationError()
		}
	}
	normalized := upper
	if market == "us" {
		normalized = strings.NewReplacer("-", ".", "/", ".").Replace(upper)
	}
	currency := "KRW"
	unit := "shares"
	switch market {
	case "us":
		currency, unit = "USD", "shares"
	case "crypto":
		unit = "base_asset"
		if quote, _, ok := strings.Cut(normalized, "-"); ok && quote != "" {
			currency = quote
		} else {
			currency = "quote_unknown"
		}
	}
	return request{
		symbol: rawSymbol, market: market, normalized: normalized, currency: currency, unit: unit,
		tf: tf, from: from, to: to, explicitMarket: explicit, limit: limit, cursor: p.Cursor,
	}, nil
}

func kstWindow(start, end time.Time) (time.Time, time.Time) {
	sy, sm, sd := start.UTC().Date()
	ey, em, ed := end.UTC().Date()
	lo := time.Date(sy, sm, sd, 0, 0, 0, 0, kst)
	hi := time.Date(ey, em, ed+1, 0, 0, 0, 0, kst)
	return lo, hi
}

// paramsDigest matches AT envelope.params_digest: sorted key=value joined by '|',
// sha256 hex truncated to 8. The fillwire source is omitted like an AT reader
// with the FILLWIRE_CHART_API_ENABLED gate off.
func paramsDigest(v map[string]string) string {
	keys := make([]string, 0, len(v))
	for k := range v {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+"="+v[k])
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "|")))
	return hex.EncodeToString(sum[:])[:8]
}

func parseCursor(cursor string) (int, string, error) {
	m := cursorRE.FindStringSubmatch(cursor)
	if m == nil {
		return 0, "", validationError()
	}
	n, err := strconv.Atoi(m[1])
	if err != nil || n > cursorOffsetMax {
		return 0, "", validationError()
	}
	return n, m[2], nil
}

func decodeCursor(cursor *string, digest string) (int, error) {
	if cursor == nil {
		return 0, nil
	}
	n, found, err := parseCursor(*cursor)
	if err != nil || found != digest {
		return 0, validationError()
	}
	return n, nil
}

func encodeCursor(offset int, digest string) string {
	return "o" + strconv.Itoa(offset) + "-" + digest
}

type unknown struct {
	field, reason string
}

type unknowns struct {
	items []unknown
	seen  map[unknown]bool
}

func newUnknowns() *unknowns { return &unknowns{seen: map[unknown]bool{}} }

func (u *unknowns) note(field, reason string) {
	key := unknown{field, reason}
	if u.seen[key] {
		return
	}
	u.seen[key] = true
	u.items = append(u.items, key)
}

func (u *unknowns) itemsAny() []map[string]any {
	out := make([]map[string]any, 0, len(u.items))
	for _, item := range u.items {
		out = append(out, map[string]any{"field": item.field, "reason": item.reason})
	}
	return out
}

func readReason(err *ReadError) string {
	if err == nil {
		return ""
	}
	if err.Timeout {
		return "unavailable"
	}
	return "upstream_error"
}

type rowField struct {
	name  string
	value any
}

// orderedRow keeps the Python dict insertion order the null-unknown pass walks.
type orderedRow struct {
	fields []rowField
	hints  map[string]string
}

func (r *orderedRow) add(name string, value any) {
	r.fields = append(r.fields, rowField{name: name, value: value})
}

func (r *orderedRow) object() map[string]any {
	out := make(map[string]any, len(r.fields))
	for _, f := range r.fields {
		out[f.name] = f.value
	}
	return out
}

func (r *orderedRow) hasRowReason() bool {
	for _, f := range r.fields {
		if f.name == "reason" || f.name == "missing_reason" {
			if s, ok := f.value.(string); ok && s != "" {
				return true
			}
		}
	}
	return false
}

func nullUnknowns(rows []orderedRow, u *unknowns) {
	for i := range rows {
		if rows[i].hasRowReason() {
			continue
		}
		for _, f := range rows[i].fields {
			if f.value != nil {
				continue
			}
			reason := "missing_data"
			if f.name == "reason" || f.name == "missing_reason" {
				reason = "not_applicable"
			}
			if hint := rows[i].hints[f.name]; hint != "" {
				reason = hint
			}
			u.note("data."+strconv.Itoa(i)+"."+f.name, reason)
		}
	}
}

func decimalSum(values []*string) *string {
	if len(values) == 0 {
		return nil
	}
	total := new(big.Rat)
	maxScale := 0
	for _, v := range values {
		if v == nil {
			return nil
		}
		text := strings.TrimSpace(*v)
		r, ok := new(big.Rat).SetString(text)
		if !ok {
			return nil
		}
		total.Add(total, r)
		if scale := decimalScale(text); scale > maxScale {
			maxScale = scale
		}
	}
	return new(total.FloatString(maxScale))
}

func decimalScale(text string) int {
	if _, frac, ok := strings.Cut(text, "."); ok {
		return len(frac)
	}
	return 0
}

func decimalCompare(a, b string) int {
	ra, okA := new(big.Rat).SetString(a)
	rb, okB := new(big.Rat).SetString(b)
	if !okA || !okB {
		return strings.Compare(a, b)
	}
	return ra.Cmp(rb)
}
