// Package bracketplans defines the Factortrail/fillwire bracket-plan/v1 contract.
package bracketplans

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"math/big"
	"regexp"
	"strings"
	"time"
)

const (
	SchemaVersion = "bracket-plan/v1"
	MockAccount   = "kis_mock"
	Draft         = "draft"
	Approved      = "approved"
	Cancelled     = "cancelled"
	Expired       = "expired"
)

var (
	ErrInvalid            = errors.New("브래킷 계획 입력이 올바르지 않습니다.")
	ErrNotFound           = errors.New("브래킷 계획을 찾을 수 없습니다.")
	ErrConflict           = errors.New("계획 버전 또는 해시가 최신 계획과 일치하지 않습니다.")
	ErrInactive           = errors.New("취소되었거나 만료된 계획입니다.")
	ErrPickleLiveApproval = errors.New("pickle_live_approval_requires_confirmation_code")
)

type Entry struct {
	Price   string `json:"price"`
	Trigger string `json:"trigger"`
	Type    string `json:"type"`
}

type Terms struct {
	Account     string    `json:"account"`
	Market      string    `json:"market"`
	Venue       string    `json:"venue"`
	Symbol      string    `json:"symbol"`
	Side        string    `json:"side"`
	Quantity    string    `json:"quantity"`
	Entry       Entry     `json:"entry"`
	StopPrice   string    `json:"stop_price"`
	TargetPrice string    `json:"target_price"`
	ValidUntil  time.Time `json:"valid_until"`
}

type Plan struct {
	Terms
	ID        string    `json:"plan_id"`
	Version   int       `json:"version"`
	CreatedAt time.Time `json:"created_at"`
	CreatedBy string    `json:"created_by"`
	State     string    `json:"state"`
	Approval  *Approval `json:"approval"`
}

type Approval struct {
	ID          string    `json:"approval_id"`
	By          string    `json:"approved_by"`
	At          time.Time `json:"approved_at"`
	Channel     string    `json:"channel"`
	PlanVersion int       `json:"plan_version"`
	PlanSHA256  string    `json:"plan_sha256"`
}

type Review struct {
	ID            string `json:"plan_id"`
	Version       int    `json:"version"`
	SHA256        string `json:"plan_sha256"`
	CanonicalPlan string `json:"canonical_plan"`
}

// ReviewForApproval serializes the future approved representation without the
// approval field. The approved feed reconstructs this same payload.
func (p Plan) ReviewForApproval() (Review, error) {
	canonical, err := json.Marshal(map[string]any{
		"account": p.Account, "created_at": p.CreatedAt.UTC(), "created_by": p.CreatedBy,
		"entry": p.Entry, "market": p.Market, "plan_id": p.ID, "quantity": p.Quantity,
		"side": p.Side, "state": Approved, "stop_price": p.StopPrice, "symbol": p.Symbol,
		"target_price": p.TargetPrice, "valid_until": p.ValidUntil.UTC(),
		"venue": p.Venue, "version": p.Version,
	})
	if err != nil {
		return Review{}, err
	}
	payload := jsontext.Value(canonical)
	if err := payload.Canonicalize(); err != nil {
		return Review{}, err
	}
	sum := sha256.Sum256(payload)
	return Review{ID: p.ID, Version: p.Version, SHA256: hex.EncodeToString(sum[:]), CanonicalPlan: string(payload)}, nil
}

func ValidAccount(account string) bool {
	switch account {
	case MockAccount, "kis_live", "toss_live", "upbit_live", "binance_spot_live":
		return true
	default:
		return false
	}
}

var (
	decimal    = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?$`)
	krCode     = regexp.MustCompile(`^[A-Z0-9]{6}$`)
	usCode     = regexp.MustCompile(`^[A-Z0-9]+(\.[A-Z0-9]+)*$`)
	cryptoCode = regexp.MustCompile(`^[A-Z0-9]+-[A-Z0-9]+$`)
)

func (t Terms) Validate(now time.Time) error {
	if !ValidAccount(t.Account) || t.Venue == "" || len(t.Venue) > 64 || strings.TrimSpace(t.Venue) != t.Venue || len(t.Symbol) > 64 ||
		t.Side != "buy" || t.Entry.Type != "limit" ||
		(t.Entry.Trigger != "none" && t.Entry.Trigger != "ask_at_or_below") ||
		!t.ValidUntil.After(now) || t.ValidUntil.Year() > 9999 {
		return ErrInvalid
	}
	switch t.Market {
	case "kr":
		if !krCode.MatchString(t.Symbol) {
			return ErrInvalid
		}
	case "us":
		if !usCode.MatchString(t.Symbol) {
			return ErrInvalid
		}
	case "crypto":
		if !cryptoCode.MatchString(t.Symbol) || (t.Account == "upbit_live" && !strings.HasPrefix(t.Symbol, "KRW-")) {
			return ErrInvalid
		}
	default:
		return ErrInvalid
	}

	quantity := positiveDecimal(t.Quantity)
	entry := positiveDecimal(t.Entry.Price)
	stop := positiveDecimal(t.StopPrice)
	target := positiveDecimal(t.TargetPrice)
	if quantity == nil || (t.Market != "crypto" && !quantity.IsInt()) ||
		entry == nil || stop == nil || target == nil ||
		target.Cmp(entry) <= 0 || entry.Cmp(stop) <= 0 {
		return ErrInvalid
	}
	return nil
}

func positiveDecimal(value string) *big.Rat {
	if len(value) > 128 || !decimal.MatchString(value) {
		return nil
	}
	n, ok := new(big.Rat).SetString(value)
	if !ok || n.Sign() <= 0 {
		return nil
	}
	return n
}
