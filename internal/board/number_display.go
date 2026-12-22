package board

import (
	"bytes"
	"encoding/json"
	"math"
	"strconv"
	"strings"
)

const (
	displayPrice    = "price"
	displayQuantity = "quantity"
	displayAmount   = "amount"
)

// displayNumber formats a value at the board boundary. The input remains a
// string so decimal precision from the provider is not lost before display.
func displayNumber(value, currency, kind string) string {
	if value == "" {
		return "미제공"
	}
	n, err := strconv.ParseFloat(value, 64)
	if err != nil || math.IsNaN(n) || math.IsInf(n, 0) {
		return value
	}
	switch strings.ToUpper(currency) {
	case "KRW", "KR":
		return grouped(strconv.FormatFloat(math.Round(n), 'f', 0, 64))
	case "USD", "US$":
		if kind == displayQuantity {
			return grouped(trimDecimal(value))
		}
		if math.Abs(n) >= 1 {
			return grouped(strconv.FormatFloat(n, 'f', 2, 64))
		}
		return trimDecimal(value)
	default: // Crypto quotes retain the provider's significant decimal digits.
		return trimDecimal(value)
	}
}

func displayPlanPrice(currency string, value *string) string {
	if value == nil {
		return "미제공"
	}
	return displayNumber(*value, currency, displayPrice)
}

func displayPlanPriceForMarket(market, currency string, value *string) string {
	if currency == "" {
		switch market {
		case "kr":
			currency = "KRW"
		case "us":
			currency = "USD"
		default:
			currency = "CRYPTO"
		}
	}
	return displayPlanPrice(currency, value)
}

func displayPlanQuantity(market string, value *string) string {
	if value == nil {
		return "미제공"
	}
	switch market {
	case "kr":
		return displayNumber(*value, "KRW", displayQuantity)
	case "us":
		return displayNumber(*value, "USD", displayQuantity)
	default:
		return displayNumber(*value, "CRYPTO", displayQuantity)
	}
}

func displayPlanAmount(currency string, value *string) string {
	if value == nil {
		return "미제공"
	}
	return displayNumber(*value, currency, displayAmount)
}

func displayPlanAmountForMarket(market, currency string, value *string) string {
	if currency == "" {
		switch market {
		case "kr":
			currency = "KRW"
		case "us":
			currency = "USD"
		default:
			currency = "CRYPTO"
		}
	}
	return displayPlanAmount(currency, value)
}

func displayRawPrice(market string, input any) string {
	var raw []byte
	switch value := input.(type) {
	case []byte:
		raw = value
	case json.RawMessage:
		raw = value
	default:
		return "미확인"
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		var number json.Number
		if decoder.Decode(&number) != nil || number == "" {
			return "미확인"
		}
		value = number.String()
	} else if _, err := strconv.ParseFloat(value, 64); err != nil {
		return "미확인"
	}
	currency := "CRYPTO"
	if market == "kr" {
		currency = "KRW"
	} else if market == "us" {
		currency = "USD"
	}
	return displayNumber(value, currency, displayPrice)
}

func displayStoredPrice(market, currency string, venueValue *string, value *string) string {
	if value == nil {
		return "미확인"
	}
	if currency != "" {
		return displayNumber(*value, currency, displayPrice)
	}
	venue := ""
	if venueValue != nil {
		venue = *venueValue
	}
	currency = "CRYPTO"
	switch venue {
	case "KRX", "NXT", "KOSPI", "KOSDAQ":
		currency = "KRW"
	case "NASD", "NYSE", "ARCA", "AMEX":
		currency = "USD"
	default:
		switch market {
		case "kr":
			currency = "KRW"
		case "us":
			currency = "USD"
		}
	}
	return displayNumber(*value, currency, displayPrice)
}

func trimDecimal(value string) string {
	if !strings.ContainsAny(value, ".eE") {
		return value
	}
	if strings.ContainsAny(value, "eE") {
		value = strconv.FormatFloat(mustFloat(value), 'f', -1, 64)
	}
	integer, fraction, hasFraction := strings.Cut(value, ".")
	if !hasFraction {
		return value
	}
	fraction = strings.TrimRight(fraction, "0")
	if fraction == "" {
		value = integer
	} else {
		value = integer + "." + fraction
	}
	if value == "-0" || value == "" {
		return "0"
	}
	return value
}

func mustFloat(value string) float64 { n, _ := strconv.ParseFloat(value, 64); return n }

func grouped(value string) string {
	negative := strings.HasPrefix(value, "-")
	if negative {
		value = value[1:]
	}
	integer, fraction, hasFraction := strings.Cut(value, ".")
	for i := len(integer) - 3; i > 0; i -= 3 {
		integer = integer[:i] + "," + integer[i:]
	}
	value = integer
	if hasFraction {
		value += "." + fraction
	}
	if negative {
		return "-" + value
	}
	return value
}
