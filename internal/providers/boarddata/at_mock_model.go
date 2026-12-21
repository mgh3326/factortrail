// This file serves the mock_experiments and mock_round_trips retro/v1 reads
// directly from the auto_trader review schema on the shared board read-only
// PostgreSQL pool. It only issues SELECTs inside a REPEATABLE READ READ ONLY
// transaction and owns no writes.
package boarddata

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/big"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

const (
	zoneStrategy = "zone_ladder_mock.v1"
	zoneVenue    = "binance_spot_demo"

	maxSourceRows = 5000
	defaultLimit  = 100
	maxLimit      = 500
	timezoneName  = "KST"
)

var venueCurrency = map[string]string{
	"alpaca_paper":         "USD",
	"alpaca_paper_crypto":  "USD",
	"binance_spot_demo":    "USDT",
	"binance_futures_demo": "USDT",
	"kis_mock":             "KRW",
}

var validVenues = map[string]bool{
	"alpaca_paper":         true,
	"alpaca_paper_crypto":  true,
	"binance_spot_demo":    true,
	"binance_futures_demo": true,
}

var fillTimeBases = map[string]bool{
	"broker_filled_at":     true,
	"broker_activity_time": true,
	"observed_snapshot":    true,
}

// mockOrder is one row of review.mock_strategy_orders. Decimal columns are
// kept as exact text and meta is decoded with UseNumber.
type mockOrder struct {
	ID            int64
	StrategyID    string
	Venue         string
	AccountRef    string
	EpisodeID     string
	Symbol        string
	Side          string
	Qty           *string
	Notional      *string
	ClientOrderID string
	BrokerOrderID *string
	Status        string
	OpenedAt      *time.Time
	ClosedAt      *time.Time
	EntryPrice    *string
	ExitPrice     *string
	RealizedPnL   *string
	Meta          map[string]any
}

// zoneCandidate is one row of review.zone_ladder_mock_candidates.
type zoneCandidate struct {
	AccountRef   string
	CandidateKey string
	Symbol       string
	Active       bool
	Payload      map[string]any
}

type snapshot struct {
	orders       []*mockOrder
	candidates   []*zoneCandidate
	ordersOK     bool
	ordersCap    bool
	ordersReason string
	candidatesOK bool
	candQueried  bool
	candReason   string
	paged        bool
	pageEpisodes []episodeView
	pageTotal    *int
	pageHasMore  bool
}

type legView struct {
	ref         string
	role        string
	side        string
	brokerSide  string
	status      string
	brokerBound bool
	quantity    *string
	notional    *string
}

type episodeView struct {
	StrategyID    string
	Venue         string
	AccountRef    string
	EpisodeID     string
	RefKey        string
	Side          string
	State         string
	Reason        string
	OpenedAt      *time.Time
	ClosedAt      *time.Time
	FillTime      *time.Time
	FillTimeBasis string
	EntryPrice    *string
	ExitPrice     *string
	RealizedPnL   *string
	Legs          []legView
	Closed        bool
	PnLKnown      bool
}

func (e episodeView) rowMap() map[string]any {
	legs := make([]map[string]any, 0, len(e.Legs))
	for _, l := range e.Legs {
		m := map[string]any{
			"leg_ref":            l.ref,
			"role":               l.role,
			"side":               l.side,
			"broker_side":        l.brokerSide,
			"status":             l.status,
			"broker_order_bound": l.brokerBound,
		}
		if l.quantity != nil {
			m["quantity"] = canonicalDecimalOr(*l.quantity)
		}
		if l.notional != nil {
			m["notional"] = canonicalDecimalOr(*l.notional)
		}
		legs = append(legs, m)
	}
	row := map[string]any{
		"strategy_id":         e.StrategyID,
		"round_trip_ref":      makeRef("mock_round_trip", e.RefKey),
		"environment":         e.Venue,
		"mode":                "mock",
		"side":                nullableString(e.Side),
		"state":               e.State,
		"reason":              nullableString(e.Reason),
		"opened_at":           isoTime(e.OpenedAt),
		"closed_at":           isoTime(e.ClosedAt),
		"fill_time":           isoTime(e.FillTime),
		"fill_time_basis":     nullableString(e.FillTimeBasis),
		"entry_price":         nullableDecimal(e.EntryPrice),
		"exit_price":          nullableDecimal(e.ExitPrice),
		"realized_pnl_amount": nullableDecimal(e.RealizedPnL),
		"currency":            currencyFor(e.Venue),
		"unit":                "currency",
		"basis":               "inference",
		"legs":                legs,
	}
	return row
}

func nullableString(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func nullableDecimal(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

func currencyFor(venue string) string {
	if c, ok := venueCurrency[venue]; ok {
		return c
	}
	return "unknown"
}

func makeRef(kind string, internal any) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("retro.v1|%s|%v", kind, internal)))
	return kind + "-" + hex.EncodeToString(sum[:])[:20]
}

func isoTime(t *time.Time) any {
	if t == nil {
		return nil
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func decodeJSONMap(raw string) map[string]any {
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	var out map[string]any
	if err := dec.Decode(&out); err != nil {
		return nil
	}
	return out
}

func metaString(m map[string]any, key string) (string, bool) {
	if m == nil {
		return "", false
	}
	v, ok := m[key]
	if !ok || v == nil {
		return "", false
	}
	switch s := v.(type) {
	case string:
		return s, true
	case json.Number:
		return s.String(), true
	default:
		return "", false
	}
}

func metaDecimal(m map[string]any, key string) (*big.Rat, bool) {
	s, ok := metaString(m, key)
	if !ok {
		return nil, false
	}
	return parseDecimal(s)
}

func metaInt(m map[string]any, key string) (int64, bool) {
	s, ok := metaString(m, key)
	if !ok {
		return 0, false
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0, false
	}
	return n, true
}

func metaTime(m map[string]any, key string) *time.Time {
	s, ok := metaString(m, key)
	if !ok || strings.TrimSpace(s) == "" {
		return nil
	}
	t, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(s))
	if err != nil {
		return nil
	}
	t = t.UTC()
	return &t
}

func metaFillBasis(m map[string]any) string {
	basis, ok := metaString(m, "fill_time_basis")
	if !ok || !fillTimeBases[basis] {
		return ""
	}
	return basis
}

func rowFillTime(r *mockOrder) (*time.Time, string) {
	if t := metaTime(r.Meta, "filled_at"); t != nil {
		return t, metaFillBasis(r.Meta)
	}
	if t := metaTime(r.Meta, "fill_observed_at"); t != nil {
		return t, "observed_snapshot"
	}
	return nil, ""
}

func rowObservedTime(r *mockOrder) *time.Time {
	if t := metaTime(r.Meta, "fill_observed_at"); t != nil {
		return t
	}
	if r.ClosedAt != nil {
		return r.ClosedAt
	}
	if t := metaTime(r.Meta, "filled_at"); t != nil {
		return t
	}
	return nil
}

func legStatus(r *mockOrder) string { return r.Status }

func brokerSide(side string) string {
	switch side {
	case "sell", "short":
		return "sell"
	default:
		return "buy"
	}
}

func newLeg(r *mockOrder, role string) legView {
	m := legView{
		ref:         makeRef("mock_leg", r.ID),
		role:        role,
		side:        r.Side,
		brokerSide:  brokerSide(r.Side),
		status:      legStatus(r),
		brokerBound: r.BrokerOrderID != nil,
	}
	if r.Qty != nil && strings.TrimSpace(*r.Qty) != "" {
		q := canonicalDecimalOr(*r.Qty)
		m.quantity = &q
	}
	if r.Notional != nil && strings.TrimSpace(*r.Notional) != "" {
		n := canonicalDecimalOr(*r.Notional)
		m.notional = &n
	}
	return m
}

func sortedByID(rows []*mockOrder) []*mockOrder {
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].ID < rows[j].ID })
	return rows
}

// ----- classification and episode grouping -----

func isLevelPlanRow(r *mockOrder) bool {
	leg, ok := metaString(r.Meta, "leg")
	if !ok || (leg != "entry" && leg != "target" && leg != "stop") {
		return false
	}
	if executor, _ := metaString(r.Meta, "executor"); executor == "level_plan_mock" {
		return true
	}
	return strings.HasPrefix(r.StrategyID, "level_plan.")
}

func isZoneRow(r *mockOrder) bool {
	if r.StrategyID != zoneStrategy || r.Venue != zoneVenue || r.Meta == nil {
		return false
	}
	raw, ok := r.Meta["leg"]
	if !ok {
		return false
	}
	_, object := raw.(map[string]any)
	return object
}

func identityKey(parts ...string) string {
	var b strings.Builder
	for _, part := range parts {
		fmt.Fprintf(&b, "%d:%s", len(part), part)
	}
	return b.String()
}

func levelPlanKey(r *mockOrder) string {
	planID, hasPlan := metaString(r.Meta, "plan_id")
	version, hasVersion := metaString(r.Meta, "plan_version")
	arm, _ := metaString(r.Meta, "arm")
	if hasPlan && hasVersion {
		return identityKey("level_plan", r.StrategyID, r.Venue, r.AccountRef, r.Symbol, planID, version, arm)
	}
	return identityKey("level_plan", r.StrategyID, r.Venue, r.AccountRef, r.EpisodeID, arm)
}

func buildEpisodes(snap *snapshot) []episodeView {
	legacyGroups := map[string][]*mockOrder{}
	legacyKeys := []string{}
	levelGroups := map[string][]*mockOrder{}
	levelKeys := []string{}
	zoneGroups := map[string][]*mockOrder{}
	zoneKeyList := []string{}

	for _, r := range snap.orders {
		switch {
		case isZoneRow(r):
			key := r.AccountRef + "\x00" + r.EpisodeID
			if _, ok := zoneGroups[key]; !ok {
				zoneKeyList = append(zoneKeyList, key)
			}
			zoneGroups[key] = append(zoneGroups[key], r)
		case isLevelPlanRow(r):
			key := levelPlanKey(r)
			if _, ok := levelGroups[key]; !ok {
				levelKeys = append(levelKeys, key)
			}
			levelGroups[key] = append(levelGroups[key], r)
		default:
			key := r.StrategyID + "\x00" + r.Venue + "\x00" + r.EpisodeID
			if _, ok := legacyGroups[key]; !ok {
				legacyKeys = append(legacyKeys, key)
			}
			legacyGroups[key] = append(legacyGroups[key], r)
		}
	}

	candidates := map[string]*zoneCandidate{}
	for _, c := range snap.candidates {
		candidates[c.AccountRef+"\x00"+c.CandidateKey] = c
	}

	episodes := make([]episodeView, 0, len(legacyGroups)+len(levelGroups)+len(zoneGroups))
	for _, key := range legacyKeys {
		rows := sortedByID(legacyGroups[key])
		episodes = append(episodes, buildLegacyEpisode(rows))
	}
	for _, key := range levelKeys {
		rows := sortedByID(levelGroups[key])
		episodes = append(episodes, buildLevelPlanEpisode(rows))
	}
	seenZone := map[string]bool{}
	for _, key := range zoneKeyList {
		rows := sortedByID(zoneGroups[key])
		seenZone[key] = true
		var cand *zoneCandidate
		if len(rows) > 0 {
			cand = candidates[rows[0].AccountRef+"\x00"+rows[0].EpisodeID]
		}
		episodes = append(episodes, buildZoneEpisode(rows, cand))
	}
	for key, cand := range candidates {
		if seenZone[key] {
			continue
		}
		episodes = append(episodes, buildCandidateOnlyEpisode(cand))
	}
	sortEpisodes(episodes)
	return episodes
}

func episodeSortKey(e episodeView) string {
	return strings.Join([]string{e.StrategyID, e.Venue, e.EpisodeID, e.AccountRef}, "|")
}

func sortEpisodes(episodes []episodeView) {
	sort.SliceStable(episodes, func(i, j int) bool {
		a, b := episodes[i], episodes[j]
		if (a.OpenedAt == nil) != (b.OpenedAt == nil) {
			return a.OpenedAt != nil
		}
		if a.OpenedAt != nil && b.OpenedAt != nil && !a.OpenedAt.Equal(*b.OpenedAt) {
			return a.OpenedAt.Before(*b.OpenedAt)
		}
		return episodeSortKey(a) < episodeSortKey(b)
	})
}

// ----- legacy episodes (ROB-1474 US paper/crypto etc.) -----

func buildLegacyEpisode(rows []*mockOrder) episodeView {
	var entry *mockOrder
	exits := make([]*mockOrder, 0, len(rows))
	for _, r := range rows {
		if entry == nil && (r.Side == "buy" || r.Side == "short") && r.ClientOrderID == r.EpisodeID {
			entry = r
		}
		if r.Side == "sell" || r.Side == "cover" {
			exits = append(exits, r)
		}
	}
	sort.SliceStable(exits, func(i, j int) bool { return exits[i].ID < exits[j].ID })

	state, reason := legacyState(entry, exits)
	closed := state == "closed"
	view := episodeView{
		StrategyID: rows[0].StrategyID,
		Venue:      rows[0].Venue,
		AccountRef: rows[0].AccountRef,
		EpisodeID:  rows[0].EpisodeID,
		RefKey:     rows[0].StrategyID + "|" + rows[0].Venue + "|" + rows[0].EpisodeID,
		State:      state,
		Reason:     reason,
		Closed:     closed,
	}
	if entry != nil {
		view.Side = entry.Side
		view.OpenedAt = entry.OpenedAt
		if entry.EntryPrice != nil {
			if out, ok := canonicalDecimal(*entry.EntryPrice); ok {
				view.EntryPrice = &out
			}
		}
	}
	var fillLeg *mockOrder
	if closed {
		if entry != nil {
			if entry.ExitPrice != nil {
				if out, ok := canonicalDecimal(*entry.ExitPrice); ok {
					view.ExitPrice = &out
				}
			}
			if entry.ClosedAt != nil {
				view.ClosedAt = entry.ClosedAt
			}
			if entry.RealizedPnL != nil {
				if out, ok := canonicalDecimal(*entry.RealizedPnL); ok {
					view.RealizedPnL = &out
					view.PnLKnown = true
				}
			}
		}
		for i := len(exits) - 1; i >= 0; i-- {
			if _, ok := metaString(exits[i].Meta, "filled_at"); ok {
				fillLeg = exits[i]
				break
			}
		}
	} else if entry != nil {
		if _, ok := metaString(entry.Meta, "filled_at"); ok {
			fillLeg = entry
		}
	}
	if fillLeg != nil {
		view.FillTime, view.FillTimeBasis = rowFillTime(fillLeg)
	}
	if entry != nil {
		view.Legs = append(view.Legs, newLeg(entry, "entry"))
	}
	for _, exit := range exits {
		view.Legs = append(view.Legs, newLeg(exit, "exit"))
	}
	return view
}

func legacyState(entry *mockOrder, exits []*mockOrder) (string, string) {
	if entry == nil {
		return "unresolved", "incomplete_evidence"
	}
	legs := append([]*mockOrder{entry}, exits...)
	for _, leg := range legs {
		if leg.Status == "sending" || leg.Status == "uncertain" {
			return "unresolved", "uncertain_leg"
		}
	}
	switch entry.Status {
	case "planned":
		return "not_filled", "not_sent"
	case "rejected":
		return "not_filled", "rejected"
	case "canceled":
		return "not_filled", "canceled"
	case "closed":
		if entry.RealizedPnL == nil {
			return "closed", "pnl_unrecorded"
		}
		if _, ok := parseDecimal(*entry.RealizedPnL); !ok {
			return "closed", "pnl_unrecorded"
		}
		return "closed", ""
	case "accepted", "partially_filled":
		return "open", "awaiting_fill"
	default:
		return "open", "awaiting_close_evidence"
	}
}

// ----- level-plan mock executor episodes -----

type levelFill struct {
	row      *mockOrder
	grossQty *big.Rat
	heldQty  *big.Rat
	price    *big.Rat
	priceOK  bool
	role     string
}

func levelFilledQty(r *mockOrder) (*big.Rat, bool) {
	q, ok := metaDecimal(r.Meta, "filled_qty")
	if !ok {
		return nil, false
	}
	return q, true
}

func levelHeldQty(r *mockOrder, filled *big.Rat) *big.Rat {
	if net, ok := metaDecimal(r.Meta, "net_qty"); ok {
		return net
	}
	return new(big.Rat).Set(filled)
}

func buildLevelPlanEpisode(rows []*mockOrder) episodeView {
	entries := make([]*mockOrder, 0, 1)
	exits := make([]*mockOrder, 0, len(rows))
	for _, r := range rows {
		leg, _ := metaString(r.Meta, "leg")
		if leg == "entry" {
			entries = append(entries, r)
		} else {
			exits = append(exits, r)
		}
	}
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].ID < entries[j].ID })
	sort.SliceStable(exits, func(i, j int) bool { return exits[i].ID < exits[j].ID })
	all := append(append([]*mockOrder{}, entries...), exits...)

	view := episodeView{
		StrategyID: rows[0].StrategyID,
		Venue:      rows[0].Venue,
		AccountRef: rows[0].AccountRef,
		EpisodeID:  rows[0].EpisodeID,
		RefKey:     levelPlanKey(rows[0]),
	}
	if view.EpisodeID == "" {
		planID, _ := metaString(rows[0].Meta, "plan_id")
		version, _ := metaString(rows[0].Meta, "plan_version")
		view.EpisodeID = "plan-" + planID + "-v" + version
	}
	if len(entries) > 0 && (entries[0].Side == "buy" || entries[0].Side == "short") {
		view.Side = entries[0].Side
	}

	unresolvedLeg := false
	missingEvidence := false
	fillsByRole := map[string][]levelFill{"entry": {}, "exit": {}}
	for _, r := range all {
		if r.Status == "sending" || r.Status == "uncertain" {
			unresolvedLeg = true
		}
		leg, _ := metaString(r.Meta, "leg")
		role := "exit"
		if leg == "entry" {
			role = "entry"
		}
		var price *string
		if r.Side == "buy" {
			price = r.EntryPrice
		} else {
			price = r.ExitPrice
		}
		filled, hasQty := levelFilledQty(r)
		qtyStatus := r.Status == "filled" || r.Status == "partially_filled" || r.Status == "closed"
		if qtyStatus && (!hasQty || filled.Sign() <= 0) {
			missingEvidence = true
		}
		if hasQty && filled.Sign() > 0 && r.Status != "sending" && r.Status != "uncertain" {
			var priceRat *big.Rat
			priceOK := false
			if price != nil {
				if pr, ok := parseDecimal(*price); ok {
					priceRat, priceOK = pr, true
				}
			}
			fillsByRole[role] = append(fillsByRole[role], levelFill{
				row: r, grossQty: filled, heldQty: levelHeldQty(r, filled), price: priceRat, priceOK: priceOK, role: role,
			})
		}
	}

	state, reason := "", ""
	entryFills := fillsByRole["entry"]
	exitFills := fillsByRole["exit"]
	entryQty := zeroRat()
	entryHeld := zeroRat()
	entryCost := zeroRat()
	entryCostKnown := true
	entryFirstTime := (*time.Time)(nil)
	for _, f := range entryFills {
		entryQty = ratAdd(entryQty, f.grossQty)
		entryHeld = ratAdd(entryHeld, f.heldQty)
		if f.priceOK {
			entryCost = ratAdd(entryCost, ratMul(f.grossQty, f.price))
		} else {
			entryCostKnown = false
		}
		if t, _ := rowFillTime(f.row); t != nil {
			if entryFirstTime == nil || t.Before(*entryFirstTime) {
				entryFirstTime = t
			}
		}
	}
	exitQty := zeroRat()
	exitProceeds := zeroRat()
	exitProceedsKnown := true
	for _, f := range exitFills {
		exitQty = ratAdd(exitQty, f.grossQty)
		if f.priceOK {
			exitProceeds = ratAdd(exitProceeds, ratMul(f.grossQty, f.price))
		} else {
			exitProceedsKnown = false
		}
	}

	switch {
	case len(entries) == 0:
		state, reason = "unresolved", "incomplete_evidence"
	case unresolvedLeg:
		state, reason = "unresolved", "uncertain_leg"
	case missingEvidence:
		state, reason = "unresolved", "incomplete_evidence"
	case entryQty.Sign() == 0:
		hasAccepted, hasRejected, hasCanceled := false, false, false
		for _, r := range entries {
			switch r.Status {
			case "accepted":
				hasAccepted = true
			case "rejected":
				hasRejected = true
			case "canceled":
				hasCanceled = true
			}
		}
		switch {
		case hasAccepted:
			state, reason = "open", "awaiting_fill"
		case hasRejected:
			state, reason = "not_filled", "rejected"
		case hasCanceled:
			state, reason = "not_filled", "canceled"
		default:
			state, reason = "not_filled", "not_sent"
		}
	default:
		position := ratSub(entryHeld, exitQty)
		if exitQty.Sign() > 0 && position.Sign() <= 0 {
			state, reason = "closed", ""
		} else {
			state, reason = "open", "awaiting_close_evidence"
		}
	}

	view.State = state
	view.Reason = reason
	view.Closed = state == "closed"
	if entryCostKnown && entryQty.Sign() > 0 {
		view.EntryPrice = averageDecimal(entryCost, entryQty)
	}
	if view.Closed && exitProceedsKnown && exitQty.Sign() > 0 {
		view.ExitPrice = averageDecimal(exitProceeds, exitQty)
	}
	if view.Closed {
		if entryCostKnown && exitProceedsKnown {
			pnl := ratSub(exitProceeds, entryCost)
			if out, ok := ratDecimal(pnl); ok {
				view.RealizedPnL = &out
				view.PnLKnown = true
			} else {
				out := ratDecimalRounded(pnl, 18)
				view.RealizedPnL = &out
				view.PnLKnown = true
			}
		} else {
			view.Reason = "pnl_unrecorded"
		}
	}

	// Opened: journal observation time of the entry fill.
	if entryQty.Sign() > 0 {
		if t := levelEntryOpened(entries); t != nil {
			view.OpenedAt = t
		} else if entryFirstTime != nil {
			view.OpenedAt = entryFirstTime
		}
	}
	if view.Closed {
		observe := levelClosedAt(exits)
		view.ClosedAt = observe
		if t, basis := levelExitFillTime(exits); t != nil {
			view.FillTime, view.FillTimeBasis = t, basis
		}
	} else if entryQty.Sign() > 0 {
		if t, basis := levelEntryFillTime(entries); t != nil {
			view.FillTime, view.FillTimeBasis = t, basis
		}
	}

	for _, r := range entries {
		view.Legs = append(view.Legs, newLeg(r, "entry"))
	}
	for _, r := range exits {
		view.Legs = append(view.Legs, newLeg(r, "exit"))
	}
	return view
}

func levelEntryOpened(entries []*mockOrder) *time.Time {
	var earliest *time.Time
	for _, r := range entries {
		var t *time.Time
		if r.OpenedAt != nil {
			t = r.OpenedAt
		} else if observed := metaTime(r.Meta, "fill_observed_at"); observed != nil {
			t = observed
		}
		if t != nil && (earliest == nil || t.Before(*earliest)) {
			earliest = t
		}
	}
	return earliest
}

func levelClosedAt(exits []*mockOrder) *time.Time {
	var latest *time.Time
	for _, r := range exits {
		filled, ok := levelFilledQty(r)
		if !ok || filled.Sign() <= 0 {
			continue
		}
		if t := rowObservedTime(r); t != nil && (latest == nil || t.After(*latest)) {
			latest = t
		}
	}
	return latest
}

func levelExitFillTime(exits []*mockOrder) (*time.Time, string) {
	var latest *time.Time
	basis := ""
	for _, r := range exits {
		filled, ok := levelFilledQty(r)
		if !ok || filled.Sign() <= 0 {
			continue
		}
		t, b := rowFillTime(r)
		if t != nil && (latest == nil || t.After(*latest)) {
			latest = t
			basis = b
		}
	}
	return latest, basis
}

func levelEntryFillTime(entries []*mockOrder) (*time.Time, string) {
	var latest *time.Time
	basis := ""
	for _, r := range entries {
		filled, ok := levelFilledQty(r)
		if !ok || filled.Sign() <= 0 {
			continue
		}
		t, b := rowFillTime(r)
		if t != nil && (latest == nil || t.After(*latest)) {
			latest = t
			basis = b
		}
	}
	return latest, basis
}

// ----- zone ladder candidate episodes -----

type zoneTrade struct {
	qty     *big.Rat
	price   *big.Rat
	baseFee *big.Rat
	timeMs  int64
	hasTime bool
}

func zoneTrades(r *mockOrder) ([]zoneTrade, bool) {
	raw, ok := r.Meta["zone_evidence"]
	if !ok || raw == nil {
		return nil, false
	}
	evidence, ok := raw.(map[string]any)
	if !ok {
		return nil, false
	}
	rawTrades, ok := evidence["trades"]
	if !ok {
		return []zoneTrade{}, true
	}
	list, ok := rawTrades.([]any)
	if !ok {
		return nil, false
	}
	out := make([]zoneTrade, 0, len(list))
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			return nil, false
		}
		qty, ok := mapDecimal(m, "qty")
		if !ok || qty.Sign() <= 0 {
			return nil, false
		}
		price, ok := mapDecimal(m, "price")
		if !ok || price.Sign() <= 0 {
			return nil, false
		}
		fee := zeroRat()
		if rawFee, exists := m["base_fee"]; exists && rawFee != nil {
			var feeOK bool
			fee, feeOK = mapDecimal(m, "base_fee")
			if !feeOK || fee.Sign() < 0 || fee.Cmp(qty) >= 0 {
				return nil, false
			}
		}
		trade := zoneTrade{qty: qty, price: price, baseFee: fee}
		if rawTime, exists := m["time_ms"]; exists && rawTime != nil {
			ms, ok := scalarInt(rawTime)
			if ok && ms > 0 {
				trade.timeMs = ms
				trade.hasTime = true
			}
		}
		out = append(out, trade)
	}
	return out, true
}

func mapDecimal(m map[string]any, key string) (*big.Rat, bool) {
	v, ok := m[key]
	if !ok || v == nil {
		return nil, false
	}
	var s string
	switch x := v.(type) {
	case string:
		s = x
	case json.Number:
		s = x.String()
	default:
		return nil, false
	}
	return parseDecimal(s)
}

func scalarInt(v any) (int64, bool) {
	switch x := v.(type) {
	case json.Number:
		n, err := x.Int64()
		return n, err == nil
	case string:
		n, err := strconv.ParseInt(x, 10, 64)
		return n, err == nil
	default:
		return 0, false
	}
}

func candidateStatus(c *zoneCandidate) string {
	if c == nil {
		return ""
	}
	if status, ok := metaString(c.Payload, "status"); ok {
		return status
	}
	if c.Active {
		return "active"
	}
	return ""
}

func candidateTerminal(c *zoneCandidate) bool {
	if c == nil {
		return false
	}
	status := candidateStatus(c)
	return !c.Active || (status != "" && status != "active")
}

func candidateDust(c *zoneCandidate) (*big.Rat, *big.Rat) {
	if c == nil {
		return nil, nil
	}
	dust, ok := metaDecimal(c.Payload, "dust")
	if !ok {
		return nil, nil
	}
	price, ok := metaDecimal(c.Payload, "dust_price")
	if !ok {
		return dust, nil
	}
	return dust, price
}

func timeFromMs(ms int64) *time.Time {
	if ms <= 0 {
		return nil
	}
	t := time.UnixMilli(ms).UTC()
	return &t
}

func zoneRefKey(account, episodeID string) string {
	return identityKey(zoneStrategy, zoneVenue, account, episodeID)
}

func buildZoneEpisode(rows []*mockOrder, cand *zoneCandidate) episodeView {
	view := episodeView{
		StrategyID: zoneStrategy,
		Venue:      zoneVenue,
		AccountRef: rows[0].AccountRef,
		EpisodeID:  rows[0].EpisodeID,
		RefKey:     zoneRefKey(rows[0].AccountRef, rows[0].EpisodeID),
	}
	buys := make([]*mockOrder, 0, len(rows))
	sells := make([]*mockOrder, 0, len(rows))
	for _, r := range rows {
		if r.Side == "buy" {
			buys = append(buys, r)
		} else {
			sells = append(sells, r)
		}
	}
	sort.SliceStable(buys, func(i, j int) bool { return buys[i].ID < buys[j].ID })
	sort.SliceStable(sells, func(i, j int) bool { return sells[i].ID < sells[j].ID })
	if len(buys) > 0 {
		view.Side = "buy"
	}

	unresolvedLeg := false
	missingEvidence := false
	buyQty := zeroRat()
	buyFees := zeroRat()
	buySpend := zeroRat()
	sellQty := zeroRat()
	sellFees := zeroRat()
	sellProceeds := zeroRat()
	var firstBuyTime, lastBuyTime, lastSellFillTime, lastSellClosedAt *time.Time

	collect := func(rows []*mockOrder, side string) {
		for _, r := range rows {
			if r.Status == "sending" || r.Status == "uncertain" {
				unresolvedLeg = true
				continue
			}
			fillStatus := r.Status == "closed" || r.Status == "filled" || r.Status == "partially_filled"
			if !fillStatus {
				continue
			}
			trades, ok := zoneTrades(r)
			if !ok || len(trades) == 0 {
				missingEvidence = true
				continue
			}
			if side == "sell" && r.ClosedAt != nil {
				if lastSellClosedAt == nil || r.ClosedAt.After(*lastSellClosedAt) {
					t := *r.ClosedAt
					lastSellClosedAt = &t
				}
			}
			for _, t := range trades {
				if side == "buy" {
					buyQty = ratAdd(buyQty, t.qty)
					buyFees = ratAdd(buyFees, t.baseFee)
					buySpend = ratAdd(buySpend, ratMul(t.qty, t.price))
				} else {
					sellQty = ratAdd(sellQty, t.qty)
					sellFees = ratAdd(sellFees, t.baseFee)
					sellProceeds = ratAdd(sellProceeds, ratMul(t.qty, t.price))
				}
				if t.hasTime {
					ts := timeFromMs(t.timeMs)
					if side == "buy" {
						if firstBuyTime == nil || ts.Before(*firstBuyTime) {
							firstBuyTime = ts
						}
						if lastBuyTime == nil || ts.After(*lastBuyTime) {
							lastBuyTime = ts
						}
					} else if lastSellFillTime == nil || ts.After(*lastSellFillTime) {
						lastSellFillTime = ts
					}
				}
			}
		}
	}
	collect(buys, "buy")
	collect(sells, "sell")

	working := false
	plannedOnly := true
	hasRejected, hasCanceled := false, false
	for _, r := range buys {
		switch r.Status {
		case "accepted", "partially_filled":
			working = true
			plannedOnly = false
		case "sending", "uncertain", "closed", "filled":
			plannedOnly = false
		case "canceled":
			hasCanceled = true
			plannedOnly = false
		case "rejected":
			hasRejected = true
			plannedOnly = false
		}
	}
	for _, r := range sells {
		if r.Status == "accepted" || r.Status == "partially_filled" {
			working = true
		}
	}

	state, reason := "", ""
	switch {
	case unresolvedLeg:
		state, reason = "unresolved", "uncertain_leg"
	case missingEvidence:
		state, reason = "unresolved", "incomplete_evidence"
	case len(buys) == 0:
		state, reason = "unresolved", "incomplete_evidence"
	case buyQty.Sign() == 0:
		switch {
		case working:
			state, reason = "open", "awaiting_fill"
		case hasRejected:
			state, reason = "not_filled", "rejected"
		case hasCanceled:
			state, reason = "not_filled", "canceled"
		default:
			state, reason = "not_filled", "not_sent"
		}
		if plannedOnly && !working && !hasRejected && !hasCanceled {
			state, reason = "not_filled", "not_sent"
		}
	default:
		held := ratSub(buyQty, buyFees)
		remaining := ratSub(held, ratAdd(sellQty, sellFees))
		terminal := candidateTerminal(cand)
		dust, dustPrice := candidateDust(cand)
		hasDust := dust != nil && dustPrice != nil && dust.Cmp(remaining) == 0
		switch {
		case remaining.Sign() < 0:
			state, reason = "unresolved", "incomplete_evidence"
		case sellQty.Sign() > 0 && remaining.Sign() == 0:
			state, reason = "closed", ""
		case working || (!terminal && cand != nil):
			state, reason = "open", "awaiting_close_evidence"
		case terminal && hasDust:
			state, reason = "closed", ""
		case terminal:
			state, reason = "unresolved", "incomplete_evidence"
		default:
			state, reason = "open", "awaiting_close_evidence"
		}
		if state == "closed" && hasDust && sellQty.Sign() == 0 {
			// A terminal episode with dust but no proven sell fill is not a close.
			state, reason = "unresolved", "incomplete_evidence"
		}
	}

	view.State = state
	view.Reason = reason
	view.Closed = state == "closed"
	if firstBuyTime != nil {
		view.OpenedAt = firstBuyTime
	}
	if buyQty.Sign() > 0 {
		view.EntryPrice = averageDecimal(buySpend, buyQty)
	}
	if view.Closed {
		if sellQty.Sign() > 0 {
			view.ExitPrice = averageDecimal(sellProceeds, sellQty)
		}
		pnl := ratSub(sellProceeds, buySpend)
		if d, price := candidateDust(cand); d != nil && price != nil {
			held := ratSub(buyQty, buyFees)
			remaining := ratSub(held, ratAdd(sellQty, sellFees))
			if remaining.Sign() > 0 && d.Cmp(remaining) == 0 {
				pnl = ratAdd(pnl, ratMul(d, price))
			}
		}
		if out, ok := ratDecimal(pnl); ok {
			view.RealizedPnL = &out
			view.PnLKnown = true
		} else {
			out := ratDecimalRounded(pnl, 18)
			view.RealizedPnL = &out
			view.PnLKnown = true
		}
		view.ClosedAt = lastSellClosedAt
		if lastSellFillTime != nil {
			view.FillTime = lastSellFillTime
			view.FillTimeBasis = "broker_activity_time"
		}
	} else if lastBuyTime != nil {
		view.FillTime = lastBuyTime
		view.FillTimeBasis = "broker_activity_time"
	}

	for _, r := range buys {
		view.Legs = append(view.Legs, newLeg(r, "entry"))
	}
	for _, r := range sells {
		view.Legs = append(view.Legs, newLeg(r, "exit"))
	}
	return view
}

func buildCandidateOnlyEpisode(c *zoneCandidate) episodeView {
	status := candidateStatus(c)
	view := episodeView{
		StrategyID: zoneStrategy,
		Venue:      zoneVenue,
		AccountRef: c.AccountRef,
		EpisodeID:  c.CandidateKey,
		RefKey:     zoneRefKey(c.AccountRef, c.CandidateKey),
		State:      "not_filled",
		Reason:     "not_sent",
	}
	legs, _ := c.Payload["legs"].([]any)
	if !c.Active && status != "" && status != "active" && status != "unfilled" && status != "contact_before_dispatch" && len(legs) > 0 {
		view.State = "unresolved"
		view.Reason = "incomplete_evidence"
	}
	return view
}

// ----- envelope / pagination -----

type unknownList struct {
	items []map[string]string
	seen  map[string]bool
}

func newUnknowns() *unknownList {
	return &unknownList{items: []map[string]string{}, seen: map[string]bool{}}
}

func (u *unknownList) note(field, reason string) {
	key := field + "\x00" + reason
	if u.seen[key] {
		return
	}
	u.seen[key] = true
	u.items = append(u.items, map[string]string{"field": field, "reason": reason})
}

const (
	reasonNotRead       = "not_read"
	reasonUnavailable   = "unavailable"
	reasonUpstreamError = "upstream_error"
	reasonCountUnavail  = "count_unavailable"
	reasonMissingData   = "missing_data"
	reasonNotApplicable = "not_applicable"
	reasonIncomplete    = "incomplete_evidence"
)

const mockCursorVersion = "db-v1"

func readerParamsDigest(op string, params map[string]*string) string {
	versioned := make(map[string]*string, len(params)+1)
	for k, v := range params {
		versioned[k] = v
	}
	version := mockCursorVersion
	versioned["reader"] = &version
	return paramsDigest(op, versioned)
}

func paramsDigest(op string, params map[string]*string) string {
	keys := make([]string, 0, len(params)+1)
	keys = append(keys, "op")
	for k := range params {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		var value string
		if k == "op" {
			value = op
		} else if params[k] == nil {
			value = "None"
		} else {
			value = *params[k]
		}
		parts = append(parts, k+"="+value)
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "|")))
	return hex.EncodeToString(sum[:])[:8]
}

func encodeCursor(offset int, digest string) string {
	return fmt.Sprintf("o%d-%s", offset, digest)
}

const maxCursorOffset = 1 << 30

func decodeCursor(cursor *string, digest string) (int, *autotrader.CallError) {
	if cursor == nil {
		return 0, nil
	}
	s := *cursor
	if len(s) < 4 || s[0] != 'o' {
		return 0, validationError()
	}
	dash := strings.LastIndexByte(s, '-')
	if dash <= 1 || dash != len(s)-9 {
		return 0, validationError()
	}
	if s[dash+1:] != digest {
		return 0, validationError()
	}
	n, err := strconv.Atoi(s[1:dash])
	if err != nil || n < 0 || n > maxCursorOffset {
		return 0, validationError()
	}
	return n, nil
}

func validationError() *autotrader.CallError {
	return &autotrader.CallError{Code: autotrader.ErrorCodeValidationError}
}

func checkLimit(limit *int) (int, *autotrader.CallError) {
	if limit == nil {
		return defaultLimit, nil
	}
	if *limit < 1 || *limit > maxLimit {
		return 0, validationError()
	}
	return *limit, nil
}

func checkStrategyID(value *string) (*string, *autotrader.CallError) {
	if value == nil {
		return nil, nil
	}
	s := strings.TrimSpace(*value)
	if s == "" || len(s) > 128 || !validCode(s) {
		return nil, validationError()
	}
	return &s, nil
}

func validCode(s string) bool {
	for i := range len(s) {
		c := s[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' || c == '.' || c == ':' || c == '-' {
			continue
		}
		return false
	}
	return true
}

func checkVenue(venue *autotrader.MockRoundTripsParamsVenue) (*string, *autotrader.CallError) {
	if venue == nil {
		return nil, nil
	}
	s := string(*venue)
	if !validVenues[s] {
		return nil, validationError()
	}
	return &s, nil
}

func buildPage(
	asOf time.Time,
	dataAsOf *time.Time,
	rows []episodeView,
	total *int,
	limit int,
	cursor *string,
	digest string,
	offset int,
	sources *unknownList,
	rowUnknowns ...[]map[string]string,
) autotrader.Result {
	if offset < 0 {
		offset = 0
	}
	pageEnd := offset + limit
	if offset > len(rows) {
		offset = len(rows)
		pageEnd = len(rows)
	}
	if pageEnd > len(rows) {
		pageEnd = len(rows)
	}
	page := rows[offset:pageEnd]
	hasMore := pageEnd < len(rows)

	unknowns := newUnknowns()
	for _, item := range sources.items {
		unknowns.note(item["field"], item["reason"])
	}
	if total == nil {
		unknowns.note("total", reasonCountUnavail)
	}
	data := make([]map[string]any, 0, len(page))
	for i, ep := range page {
		row := ep.rowMap()
		if ep.State != "closed" || ep.Reason != "" {
			// A row reason explains every null field in the row.
		} else {
			hints := map[string]string{}
			if len(rowUnknowns) > 0 && rowUnknowns[0] != nil && i < len(rowUnknowns[0]) && rowUnknowns[0][i] != nil {
				hints = rowUnknowns[0][i]
			}
			for name, value := range row {
				if value != nil {
					continue
				}
				reason := hints[name]
				if reason == "" {
					if name == "reason" || name == "missing_reason" {
						reason = reasonNotApplicable
					} else {
						reason = reasonMissingData
					}
				}
				unknowns.note(fmt.Sprintf("data.%d.%s", i, name), reason)
			}
		}
		data = append(data, row)
	}
	var nextCursor any
	if hasMore {
		nextCursor = encodeCursor(pageEnd, digest)
	}
	return autotrader.Result{
		"as_of":       asOf.UTC().Format(time.RFC3339Nano),
		"data_as_of":  isoTime(dataAsOf),
		"timezone":    timezoneName,
		"total":       nullableInt(total),
		"truncated":   hasMore,
		"limit":       limit,
		"cursor":      nullableStringPtr(cursor),
		"next_cursor": nextCursor,
		"unknowns":    unknowns.items,
		"data":        data,
	}
}

func nullableInt(i *int) any {
	if i == nil {
		return nil
	}
	return *i
}

func nullableStringPtr(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

func latestTime(values ...*time.Time) *time.Time {
	var out *time.Time
	for _, v := range values {
		if v == nil {
			continue
		}
		if out == nil || v.After(*out) {
			copy := *v
			out = &copy
		}
	}
	return out
}

func latestDataTime(orders []*mockOrder) *time.Time {
	var out *time.Time
	for _, r := range orders {
		out = latestTime(out, r.OpenedAt, r.ClosedAt)
	}
	return out
}
