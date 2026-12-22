package board

import (
	"cmp"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/mgh3326/factortrail/internal/providers/predictions"
	"github.com/mgh3326/factortrail/internal/riskreward"
)

type journalSizingTarget struct {
	Price, Weight string
}

type journalSizingLevel struct {
	Price, Weight, Label string
	Filled               bool
}

var journalSizingWeights = [3]string{"25", "25", "50"}

type journalSizingInput struct {
	Account, Risk, Entry, Stop string
	Levels                     [3]journalSizingLevel
	FilledOnly                 bool
	halfSize                   bool
	Targets                    [3]journalSizingTarget
}

type journalSizingAmounts struct {
	Quantity, Position, PlannedLoss, ExposurePercent, LossPercent string
	Levels                                                        [3]journalSizingLevelAmounts
}

type journalSizingLevelAmounts struct {
	Label, Quantity, Position string
}

func emptySizingAmounts() journalSizingAmounts {
	var out journalSizingAmounts
	for i := range out.Levels {
		out.Levels[i].Label = strconv.Itoa(i + 1)
	}
	return out
}

type journalSizingResult struct {
	journalSizingAmounts
	Loss, Average, Blended string
	TargetR                []string
	Warn                   bool
	RiskWarning            string
	Half                   *journalSizingAmounts
}

const boardRiskWarning = "근거가 여러 개 겹칠 때만"

func boardRiskPercent(text string) (*big.Rat, error) {
	if len(text) > 48 {
		return nil, errors.New("위험 비율은 48자 이내로 입력하세요.")
	}
	if text == "" {
		return big.NewRat(1, 1), nil
	}
	percent, ok := riskreward.PositiveDecimal(text)
	if !ok {
		return nil, errors.New("위험 비율은 0%보다 큰 소수로 입력하세요.")
	}
	if percent.Cmp(big.NewRat(5, 1)) > 0 {
		return nil, errors.New("위험 비율은 5%를 초과할 수 없습니다.")
	}
	return percent, nil
}

func boardRiskNote(percent *big.Rat) string {
	if percent.Cmp(big.NewRat(2, 1)) > 0 {
		return boardRiskWarning
	}
	return ""
}

func sizingPercent(amount, account *big.Rat) string {
	return rrRounded(new(big.Rat).Mul(new(big.Rat).Quo(amount, account), big.NewRat(100, 1))) + "%"
}

func journalSizingDecimal(text string) (*big.Rat, bool) {
	if len(text) > 48 {
		return nil, false
	}
	return riskreward.PositiveDecimal(text)
}

type sizingLevel struct {
	index                   int
	price, weight, distance *big.Rat
	filled                  bool
}

type sizingPlan struct {
	levels           []sizingLevel
	weightedDistance big.Rat
	direction        int
}

func journalEntryPlan(in journalSizingInput, stop *big.Rat) (sizingPlan, error) {
	var plan sizingPlan
	if in.Levels[0].Price == "" {
		in.Levels[0].Price = in.Entry
	}
	for i, level := range in.Levels {
		if level.Price == "" && !level.Filled {
			continue
		}
		price, ok := journalSizingDecimal(level.Price)
		if !ok || price.Cmp(stop) == 0 {
			return sizingPlan{}, errors.New("진입가와 손절가는 서로 다른 양수여야 합니다.")
		}
		if level.Weight == "" {
			level.Weight = journalSizingWeights[i]
		}
		weight, ok := journalSizingDecimal(level.Weight)
		if !ok {
			return sizingPlan{}, errors.New("진입 비중은 양수로 입력하세요.")
		}
		distance := new(big.Rat).Sub(price, stop)
		if plan.direction != 0 && distance.Sign() != plan.direction {
			return sizingPlan{}, errors.New("모든 진입가는 손절가의 같은 쪽에 있어야 합니다.")
		}
		plan.direction = distance.Sign()
		distance.Abs(distance)
		plan.levels = append(plan.levels, sizingLevel{i, price, weight, distance, level.Filled})
		plan.weightedDistance.Add(&plan.weightedDistance, new(big.Rat).Mul(weight, distance))
	}
	if len(plan.levels) == 0 {
		return sizingPlan{}, errors.New("진입가를 한 개 이상 입력하세요.")
	}
	return plan, nil
}

// eligibleBound returns the lowest price for a long plan and the highest for a short plan.
func (p sizingPlan) eligibleBound(filledOnly bool) *big.Rat {
	var bound *big.Rat
	for _, level := range p.levels {
		if filledOnly && !level.filled {
			continue
		}
		if bound == nil || (p.direction > 0 && level.price.Cmp(bound) < 0) || (p.direction < 0 && level.price.Cmp(bound) > 0) {
			bound = level.price
		}
	}
	return bound
}

func (p sizingPlan) amounts(budget, account *big.Rat, filledOnly bool) (journalSizingAmounts, *big.Rat) {
	// Allocate the entire budget before selecting the filled levels.
	perWeight := new(big.Rat).Quo(budget, &p.weightedDistance)
	scale := big.NewRat(1_000_000, 1)
	out := emptySizingAmounts()
	var quantity, position, loss big.Rat
	var included bool
	for _, level := range p.levels {
		if filledOnly && !level.filled {
			continue
		}
		qty := new(big.Rat).Mul(perWeight, level.weight)
		// Use the same six-decimal executable quantity for display and all totals.
		qty.Mul(qty, scale)
		qty.SetInt(new(big.Int).Quo(qty.Num(), qty.Denom()))
		qty.Quo(qty, scale)
		notional := new(big.Rat).Mul(qty, level.price)
		out.Levels[level.index].Quantity = rrText(qty)
		out.Levels[level.index].Position = rrText(notional)
		quantity.Add(&quantity, qty)
		position.Add(&position, notional)
		loss.Add(&loss, new(big.Rat).Mul(qty, level.distance))
		included = true
	}
	if !included {
		return journalSizingAmounts{}, nil
	}
	out.Quantity, out.Position, out.PlannedLoss = rrText(&quantity), rrText(&position), rrText(&loss)
	out.ExposurePercent, out.LossPercent = sizingPercent(&position, account), sizingPercent(&loss, account)
	if quantity.Sign() > 0 {
		return out, new(big.Rat).Quo(&position, &quantity)
	}
	// The single-entry lot can round to zero while its planned price still has an R.
	if len(p.levels) == 1 {
		return out, p.levels[0].price
	}
	return out, nil
}

func calculateJournalSizing(in journalSizingInput) (journalSizingResult, error) {
	percent, err := boardRiskPercent(in.Risk)
	if err != nil {
		return journalSizingResult{}, err
	}
	account, ok := journalSizingDecimal(in.Account)
	if !ok {
		return journalSizingResult{}, errors.New("계좌 규모는 양수로 입력하세요.")
	}
	stop, ok := journalSizingDecimal(in.Stop)
	if !ok {
		return journalSizingResult{}, errors.New("손절가는 양수로 입력하세요.")
	}
	plan, err := journalEntryPlan(in, stop)
	if err != nil {
		return journalSizingResult{}, err
	}
	hundred := big.NewRat(100, 1)
	budget := new(big.Rat).Quo(new(big.Rat).Mul(account, percent), hundred)
	amounts, entry := plan.amounts(budget, account, in.FilledOnly)
	if amounts.Quantity == "" {
		return journalSizingResult{}, errors.New("체결된 진입 차수를 한 개 이상 선택하세요.")
	}
	out := journalSizingResult{
		journalSizingAmounts: amounts,
		Loss:                 rrText(budget), Average: rrText(entry), RiskWarning: boardRiskNote(percent),
	}
	var distance big.Rat
	var entryBound *big.Rat
	if entry != nil {
		distance.Sub(entry, stop)
	} else {
		entryBound = plan.eligibleBound(in.FilledOnly)
	}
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
		weights.Add(&weights, weight)
		if entry == nil {
			if entryBound != nil &&
				((plan.direction > 0 && price.Cmp(entryBound) <= 0) || (plan.direction < 0 && price.Cmp(entryBound) >= 0)) {
				return journalSizingResult{}, errors.New("목표가는 진입가 기준 손절가 반대편에 있어야 합니다.")
			}
			continue
		}
		ratio := new(big.Rat).Quo(new(big.Rat).Sub(price, entry), &distance)
		if ratio.Sign() <= 0 {
			return journalSizingResult{}, errors.New("목표가는 진입가 기준 손절가 반대편에 있어야 합니다.")
		}
		out.TargetR = append(out.TargetR, rrRounded(ratio))
		blended.Add(&blended, new(big.Rat).Mul(ratio, weight))
	}
	if weights.Sign() > 0 && weights.Cmp(hundred) != 0 {
		return journalSizingResult{}, errors.New("목표 비중의 합계를 100%로 입력하세요.")
	}
	if entry == nil {
		return journalSizingResult{}, errors.New("손실 한도 안에서 계산할 수 있는 분할 진입 수량이 없습니다.")
	}
	if len(out.TargetR) > 0 {
		blended.Quo(&blended, hundred)
		out.Blended = rrRounded(&blended)
		out.Warn = blended.Cmp(big.NewRat(3, 2)) < 0
	}
	if in.halfSize {
		half, _ := plan.amounts(new(big.Rat).Quo(budget, big.NewRat(2, 1)), account, in.FilledOnly)
		out.Half = &half
	}
	return out, nil
}

func journalLosingStreak(entries []predictions.TradeJournalEntry) int {
	var closed []predictions.TradeJournalEntry
	for _, entry := range entries {
		if !entry.Deleted && entry.ClosedAt != nil {
			closed = append(closed, entry)
		}
	}
	slices.SortFunc(closed, func(a, b predictions.TradeJournalEntry) int {
		if order := b.ClosedAt.Compare(*a.ClosedAt); order != 0 {
			return order
		}
		return cmp.Compare(b.EntryID, a.EntryID)
	})
	losses := 0
	for _, entry := range closed {
		switch predictions.DeriveTradeJournal(entry).Outcome() {
		case "loss":
			losses++
		case "draw", "win":
			return losses
		}
	}
	return losses
}

type journalCalculatorView struct {
	Pause       []string `json:"-"`
	Input       journalSizingInput
	Result      *journalSizingResult
	Error       string
	Streak      int
	StreakError string
}

func (v journalCalculatorView) NormalAmounts() journalSizingAmounts {
	if v.Result != nil {
		return v.Result.journalSizingAmounts
	}
	return emptySizingAmounts()
}

func (v journalCalculatorView) HalfAmounts() journalSizingAmounts {
	if v.Result != nil && v.Result.Half != nil {
		return *v.Result.Half
	}
	return emptySizingAmounts()
}

func (s server) journalCalculatorPage(w http.ResponseWriter, r *http.Request) {
	owner, ok := s.journalInsightsOwner(w, r)
	if !ok {
		return
	}
	page := journalCalculatorView{Input: journalSizingInput{Risk: "1"}}
	loadStreak := func() {
		entries, err := s.journal.ListTradeJournalEntries(r.Context(), owner)
		if err != nil {
			page.StreakError = "연패 기록을 불러오지 못했습니다."
			return
		}
		page.Pause = journalPauseLabels(entries)
		page.Streak = journalLosingStreak(entries)
		page.Input.halfSize = page.Streak >= 2
	}
	for i, weight := range journalSizingWeights {
		page.Input.Levels[i].Weight = weight
		page.Input.Levels[i].Label = strconv.Itoa(i + 1)
	}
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
		page.Input.FilledOnly = value("filled_only") == "on"
		for i := range page.Input.Targets {
			index := strconv.Itoa(i)
			level := &page.Input.Levels[i]
			level.Price = value("entry_" + index)
			if i == 0 {
				level.Price = page.Input.Entry
			}
			if weight := value("entry_weight_" + index); weight != "" {
				level.Weight = weight
			}
			level.Filled = value("filled_"+index) == "on"
			page.Input.Targets[i] = journalSizingTarget{Price: value("target_" + index), Weight: value("weight_" + index)}
		}
		loadStreak()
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
	} else {
		loadStreak()
	}
	s.render(w, r, "journal-calculator", page, status)
}
