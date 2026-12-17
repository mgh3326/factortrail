package board

import (
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"strconv"
	"strings"

	"github.com/mgh3326/factortrail/internal/riskreward"
)

type journalSizingTarget struct {
	Price, Weight string
}

type journalSizingInput struct {
	Account, Risk, Entry, Stop string
	Targets                    [3]journalSizingTarget
}

type journalSizingResult struct {
	Loss, Quantity, Position, Blended string
	TargetR                           []string
	Warn                              bool
}

func journalSizingDecimal(text string) (*big.Rat, bool) {
	if len(text) > 48 {
		return nil, false
	}
	return riskreward.PositiveDecimal(text)
}

func calculateJournalSizing(in journalSizingInput) (journalSizingResult, error) {
	account, accountOK := journalSizingDecimal(in.Account)
	percent := big.NewRat(1, 1)
	percentOK := true
	if in.Risk != "" {
		percent, percentOK = journalSizingDecimal(in.Risk)
	}
	hundred := big.NewRat(100, 1)
	if !accountOK || !percentOK || percent.Cmp(hundred) > 0 {
		return journalSizingResult{}, errors.New("계좌 규모는 양수, 위험 비율은 0% 초과 100% 이하여야 합니다.")
	}
	entry, entryOK := journalSizingDecimal(in.Entry)
	stop, stopOK := journalSizingDecimal(in.Stop)
	if !entryOK || !stopOK || entry.Cmp(stop) == 0 {
		return journalSizingResult{}, errors.New("진입가와 손절가는 서로 다른 양수여야 합니다.")
	}
	distance := new(big.Rat).Sub(entry, stop)
	loss := new(big.Rat).Quo(new(big.Rat).Mul(account, percent), hundred)
	// Use the displayed quantity for position value and keep its stop loss within the cap.
	const quantityScale = 1_000_000
	scaled := new(big.Rat).Quo(loss, new(big.Rat).Abs(distance))
	scaled.Mul(scaled, big.NewRat(quantityScale, 1))
	units := new(big.Int).Quo(scaled.Num(), scaled.Denom())
	quantity := new(big.Rat).SetFrac(units, big.NewInt(quantityScale))
	position := new(big.Rat).Mul(quantity, entry)
	out := journalSizingResult{Loss: rrText(loss), Quantity: rrText(quantity), Position: rrText(position)}
	var weights, blended big.Rat
	for _, target := range in.Targets {
		if target.Price == "" && target.Weight == "" {
			continue
		}
		price, priceOK := journalSizingDecimal(target.Price)
		weight, weightOK := journalSizingDecimal(target.Weight)
		if !priceOK || !weightOK {
			return journalSizingResult{}, errors.New("목표가와 비중을 함께 양수로 입력하세요.")
		}
		ratio := new(big.Rat).Quo(new(big.Rat).Sub(price, entry), distance)
		if ratio.Sign() <= 0 {
			return journalSizingResult{}, errors.New("목표가는 진입가 기준 손절가 반대편에 있어야 합니다.")
		}
		out.TargetR = append(out.TargetR, rrRounded(ratio))
		weights.Add(&weights, weight)
		blended.Add(&blended, new(big.Rat).Mul(ratio, weight))
	}
	if len(out.TargetR) > 0 {
		if weights.Cmp(hundred) != 0 {
			return journalSizingResult{}, errors.New("목표 비중의 합계를 100%로 입력하세요.")
		}
		blended.Quo(&blended, hundred)
		out.Blended = rrRounded(&blended)
		out.Warn = blended.Cmp(big.NewRat(3, 2)) < 0
	}
	return out, nil
}

type journalCalculatorView struct {
	Input  journalSizingInput
	Result *journalSizingResult
	Error  string
}

func (s server) journalCalculatorPage(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.journalInsightsOwner(w, r); !ok {
		return
	}
	page := journalCalculatorView{Input: journalSizingInput{Risk: "1"}}
	status := http.StatusOK
	if r.Method == http.MethodPost {
		if !sameOrigin(r) {
			http.NotFound(w, r)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxPositionForm)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "잘못된 요청입니다.", http.StatusBadRequest)
			return
		}
		value := func(key string) string { return strings.TrimSpace(form(r, key)) }
		page.Input.Account, page.Input.Risk = value("account"), value("risk")
		page.Input.Entry, page.Input.Stop = value("entry"), value("stop")
		for i := range page.Input.Targets {
			index := strconv.Itoa(i)
			page.Input.Targets[i] = journalSizingTarget{Price: value("target_" + index), Weight: value("weight_" + index)}
		}
		result, err := calculateJournalSizing(page.Input)
		if err != nil {
			page.Error, status = err.Error(), http.StatusUnprocessableEntity
		} else {
			page.Result = &result
		}
		if r.Header.Get("Accept") == "application/json" {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(page)
			return
		}
	}
	s.render(w, r, "journal-calculator", page, status)
}
