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
	ErrInvalid  = errors.New("브래킷 계획 입력이 올바르지 않습니다.")
	ErrNotFound = errors.New("브래킷 계획을 찾을 수 없습니다.")
	ErrConflict = errors.New("계획 버전 또는 해시가 최신 계획과 일치하지 않습니다.")
	ErrInactive = errors.New("취소되었거나 만료된 계획입니다.")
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

// FieldProblem is one broken rule of a plan: the form field and the Korean
// message the operator reads beside it.
type FieldProblem struct {
	Field   string
	Message string
}

// Problems lists every rule the terms break, in form order. Validate reports
// the same rules as ErrInvalid.
func (t Terms) Problems(now time.Time) []FieldProblem {
	var problems []FieldProblem
	add := func(field, message string) { problems = append(problems, FieldProblem{Field: field, Message: message}) }
	if !ValidAccount(t.Account) {
		add("account", "계좌를 선택하세요.")
	}
	if t.Venue == "" || len(t.Venue) > 64 || strings.TrimSpace(t.Venue) != t.Venue {
		add("venue", "거래소(venue)를 입력하세요. 64자 이하이며 앞뒤 공백이 없어야 합니다.")
	}
	if len(t.Symbol) > 64 {
		add("symbol", "종목 코드가 너무 깁니다.")
	} else {
		switch t.Market {
		case "kr":
			if !krCode.MatchString(t.Symbol) {
				add("symbol", "국내 종목은 6자리 코드입니다(예: 005930).")
			}
		case "us":
			if !usCode.MatchString(t.Symbol) {
				add("symbol", "미국 종목은 대문자와 점 표기입니다(예: BRK.B).")
			}
		case "crypto":
			if !cryptoCode.MatchString(t.Symbol) || (t.Account == "upbit_live" && !strings.HasPrefix(t.Symbol, "KRW-")) {
				add("symbol", "코인은 기준통화-코인 형식입니다(예: KRW-BTC). 업비트 실계좌는 KRW- 종목만 가능합니다.")
			}
		default:
			add("market", "시장을 선택하세요.")
		}
	}
	if t.Side != "buy" {
		add("side", "v1은 매수(buy)만 지원합니다.")
	}
	if t.Entry.Type != "limit" {
		add("entry_type", "진입 유형은 지정가(limit)만 지원합니다.")
	}
	if t.Entry.Trigger != "none" && t.Entry.Trigger != "ask_at_or_below" {
		add("entry_trigger", "진입 조건을 선택하세요.")
	}
	if !t.ValidUntil.After(now) || t.ValidUntil.Year() > 9999 {
		add("valid_until", "유효기간은 지금 이후여야 합니다.")
	}
	quantity := positiveDecimal(t.Quantity)
	entry := positiveDecimal(t.Entry.Price)
	stop := positiveDecimal(t.StopPrice)
	target := positiveDecimal(t.TargetPrice)
	switch {
	case quantity == nil:
		add("quantity", "수량은 0보다 큰 숫자여야 합니다.")
	case t.Market != "crypto" && !quantity.IsInt():
		add("quantity", "국내·미국 주식 수량은 정수여야 합니다.")
	}
	if entry == nil {
		add("entry_price", "진입가는 0보다 큰 숫자여야 합니다.")
	}
	if stop == nil {
		add("stop_price", "손절가는 0보다 큰 숫자여야 합니다.")
	}
	if target == nil {
		add("target_price", "목표가는 0보다 큰 숫자여야 합니다.")
	}
	if entry != nil && stop != nil && entry.Cmp(stop) <= 0 {
		add("stop_price", "손절가는 진입가보다 낮아야 합니다.")
	}
	if entry != nil && target != nil && target.Cmp(entry) <= 0 {
		add("target_price", "목표가는 진입가보다 높아야 합니다.")
	}
	return problems
}

func (t Terms) Validate(now time.Time) error {
	if len(t.Problems(now)) > 0 {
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
