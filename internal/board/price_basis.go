package board

import "time"

// Price basis (hk 8569): a market price on the board says its trading day, its
// session and where it was read from. 종가 names a settled regular-session
// close only. A quote, a trade or a minute bar is named by its session, and the
// KR stored daily candle is not called a close: it can hold an NXT or
// after-hours last price until AT revises it (hk 8568).

const (
	sourceKRXOfficialDaily = "krx_official_daily"
	sourceKRStoredDaily    = "kr_candles_1d"
	// sourceUSDaily is the US daily candle of a finished regular session.
	sourceUSDaily        = "us_candles_1d"
	sourceKRStoredMinute = "kr_candles_1m"
)

// dailyValueName is what a daily value from source may be called.
func dailyValueName(source string) string {
	switch source {
	case sourceKRXOfficialDaily:
		return "KRX 정규장 종가"
	case sourceUSDaily:
		return "미국 정규장 종가"
	case sourceKRStoredDaily:
		return "저장 일봉 값(KRX 공식 미확인)"
	default:
		return "저장 값(정규장 확정 미확인)"
	}
}

// dailyBasisText renders an already formatted daily value with its trading day
// and source.
func dailyBasisText(day, price, source string) string {
	name := dailyValueName(source)
	if day == "" {
		day = "거래일 미확인"
	}
	if source == "" {
		source = "미확인"
	}
	return day + " " + name + " " + price + " · 출처 " + source
}

// dailyPriceText is dailyBasisText for a raw stored number of one market.
func dailyPriceText(market, day, value, source string) string {
	price := displayNumber(value, "KRW", displayPrice)
	if market == "us" {
		price = "$" + displayNumber(value, "USD", displayPrice)
	}
	return dailyBasisText(day, price, source)
}

// priceSessionNames maps AT's session codes to the name of a price that is not
// a settled close.
var priceSessionNames = map[string]string{
	"KRX_REGULAR": "장중(KRX 정규장)",
	"KRX_AFTER":   "KRX 애프터",
	"NXT_PRE":     "NXT 프리",
	"NXT_OVERLAP": "장중(NXT)",
	"NXT_POST":    "NXT 애프터",
	"US_PRE":      "미국 프리",
	"US_REGULAR":  "장중(미국 정규장)",
	"US_POST":     "미국 애프터",
	"US_DAY":      "미국 데이",
}

func priceSessionName(code string) string {
	if name, ok := priceSessionNames[code]; ok {
		return name
	}
	return "세션 미확인"
}

// minuteSessionName names the session of a minute price that carries a venue
// and a time but no session code.
func minuteSessionName(market, venue string, at time.Time) string {
	if market == "us" && usDayMarketAt(at) {
		return priceSessionName("US_DAY")
	}
	nxt := venue == "NXT" || venue == "NTX"
	switch currentSessionAt(market, at) {
	case "KRX 정규장":
		if nxt {
			return priceSessionName("NXT_OVERLAP")
		}
		return priceSessionName("KRX_REGULAR")
	case "NXT 프리":
		if nxt {
			return priceSessionName("NXT_PRE")
		}
	case "NXT 애프터":
		if nxt {
			return priceSessionName("NXT_POST")
		}
		return priceSessionName("KRX_AFTER")
	case "미국 프리":
		return priceSessionName("US_PRE")
	case "미국 정규장":
		return priceSessionName("US_REGULAR")
	case "미국 애프터":
		return priceSessionName("US_POST")
	case "상시 거래":
		return "상시 거래"
	}
	return "세션 미확인"
}

// usDayMarketAt reports whether an ET time is in the US day market: 20:00 to
// 04:00 ET on a day whose ET trading day is Monday to Friday. From 20:00 the
// trading day is the next day, so Friday 20:00 to Sunday 20:00 is not a day
// market.
func usDayMarketAt(at time.Time) bool {
	if at.IsZero() {
		return false
	}
	local := at.In(etLoc)
	hour := local.Hour()
	if hour >= 4 && hour < 20 {
		return false
	}
	day := local.Weekday()
	if hour >= 20 {
		day = (day + 1) % 7
	}
	return day != time.Saturday && day != time.Sunday
}

// tradingDay is the exchange's own date of a market time: the KST day for KR
// and the ET day for US, where the day market that opens at 20:00 ET belongs to
// the next day's session.
func tradingDay(market string, at time.Time) string {
	if at.IsZero() {
		return "거래일 미확인"
	}
	if market != "us" {
		return at.In(kst).Format(time.DateOnly)
	}
	local := at.In(etLoc)
	if local.Hour() >= 20 {
		local = local.AddDate(0, 0, 1)
	}
	return local.Format(time.DateOnly)
}

// priceBasisText is the label beside a price that is not a daily value.
func priceBasisText(day, session, source string) string {
	if source == "" {
		source = "미확인"
	}
	return day + " · " + session + " · 출처 " + source
}

// pointBasis labels a quote or minute bar read by its AT session code.
func pointBasis(session string, at time.Time) string {
	market := "kr"
	if len(session) >= 3 && session[:3] == "US_" {
		market = "us"
	}
	return "거래일 " + tradingDay(market, at) + " · " + priceSessionName(session)
}
