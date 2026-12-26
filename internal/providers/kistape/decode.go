// Package kistape decodes the fillwire kis_book_tape Redis mirror into board
// quotes and maintains the board's per-symbol view of them.
//
// fillwire appends every tape line to the streams kistape:kis-book:kr and
// kistape:kis-trade:kr with the JSONL line in the "record" field. A line names
// its kind (book, trade, resync, frame_error), the local receive time, the KIS
// session and venue, the transaction, the symbol and the raw KIS frame. The
// decoder here is pure: Decode turns one line into zero or more quotes and
// never touches Redis or the clock. Reader is the service that reads the
// streams and answers with the last quote per symbol.
package kistape

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/mgh3326/factortrail/internal/markettime"
)

// Source is the quote origin recorded with every decoded quote.
const Source = "kis_ws"

// Kind is the line or frame that produced a quote.
type Kind string

const (
	KindBook   Kind = "book"
	KindTrade  Kind = "trade"
	KindResync Kind = "resync"
)

// Supported KIS realtime transactions.
const (
	TRKRXBook  = "H0STASP0"
	TRKRXTrade = "H0STCNT0"
	TRNXTBook  = "H0NXASP0"
	TRNXTTrade = "H0NXCNT0"
)

// Venues carried by the mirror.
const (
	VenueKRX = "KRX"
	VenueNXT = "NXT"
)

// Depth is the number of price levels on each side of a book record.
const Depth = 10

// LabelNotSubscribed is shown beside a buy-board row the board does not
// subscribe to. Such a row never carries a price.
const LabelNotSubscribed = "구독 안 됨"

// LabelUnknown is shown when a session or freshness state cannot be decided.
const LabelUnknown = "미확인"

// Both record layouts carry the provider hour at index 1.
const recordHour = 1

// Field positions shared by the KRX and NXT book records. Both the official
// KIS samples and live frames agree on the first 45 fields:
// https://github.com/koreainvestment/open-trading-api/blob/f098dc73cd418042d74f3c09c8dc6b80ee50f6a0/examples_llm/domestic_stock/asking_price_krx/asking_price_krx.py
// https://github.com/koreainvestment/open-trading-api/blob/f098dc73cd418042d74f3c09c8dc6b80ee50f6a0/examples_llm/domestic_stock/asking_price_nxt/asking_price_nxt.py
const (
	bookSymbol   = 0
	bookAsk1     = 3
	bookBid1     = bookAsk1 + Depth
	bookAskQty1  = bookBid1 + Depth
	bookBidQty1  = bookAskQty1 + Depth
	bookTotalAsk = bookBidQty1 + Depth
	bookTotalBid = bookTotalAsk + 1
	bookMinWidth = bookTotalBid + 1
)

// Field positions of the expected-execution fields that follow the totals in
// the documented KRX book. Live NXT frames carry 62 fields whose mapping past
// field 44 is not verified (fillwire hk 7646), so they are read only from the
// 65-field documented NXT layout and from KRX.
const (
	bookAntcPrice    = 47 // ANTC_CNPR
	bookAntcChange   = 50 // ANTC_CNTG_VRSS
	bookAntcSign     = 51 // ANTC_CNTG_VRSS_SIGN
	bookAntcPercent  = 52 // ANTC_CNTG_PRDY_CTRT
	bookAntcMinWidth = bookAntcPercent + 1
)

// Book record widths. Live NXT frames carry 62 fields and the official sample
// 65; KRX frames carry the documented 63 or at least the shared 45.
const (
	nxtBookWidthLive   = 62
	nxtBookWidthSample = 65
)

// Field positions in one trade record (ccnl_krx columns at the pinned sample
// commit; ccnl_nxt in that commit repeats the book column list, so NXT trade
// records are read with the same positions).
const (
	tradeSymbol   = 0
	tradePrice    = 2
	tradeSign     = 3
	tradeChange   = 4
	tradePercent  = 5
	tradeQty      = 12
	tradeSideCode = 21
	tradeMinWidth = tradeSideCode + 1
)

// ProviderTime is a KIS time of day, verbatim and resolved to a KST instant.
type ProviderTime struct {
	Raw  string    // HHMMSS as the frame delivered it
	Time time.Time // the same clock time on the line's KST date
}

// Level is one side of the best bid and ask.
type Level struct {
	Price int64
	Qty   int64
}

// Quote is one decoded line applied to one symbol. A book quote carries the
// best bid and ask; a trade quote carries the print. Price, Change,
// ChangeSign and ChangePercent hold the last or expected price when the frame
// supplies one.
type Quote struct {
	Kind            Kind
	Market          string
	Symbol          string
	Venue           string
	Session         string
	SessionLabel    string
	Source          string
	ProviderTime    ProviderTime
	FirstReceivedAt time.Time

	Price         int64
	Change        int64
	ChangeSign    string
	ChangePercent string

	BestAsk *Level
	BestBid *Level

	TradePrice  int64
	TradeVolume int64

	// Freshness and Stale describe the reader's view; Decode leaves them at
	// their zero values except for Resync, which is stale by definition.
	Freshness Freshness
	Stale     bool
}

// SessionLabel maps the tape's session field to the board's label. A session
// the board does not know is 미확인, never guessed.
func SessionLabel(session string) string {
	switch session {
	case "live":
		return "실전"
	case "mock":
		return "모의"
	default:
		return LabelUnknown
	}
}

// ExpectedFrames reports whether the session is one in which frames are
// expected, which is what lets the reader call a quiet symbol stale.
func ExpectedFrames(session string) bool {
	return session == "live" || session == "mock"
}

// Freshness is how current the reader's last quote for a symbol is.
type Freshness string

const (
	FreshnessFresh   Freshness = "fresh"
	FreshnessStale   Freshness = "stale"
	FreshnessUnknown Freshness = "unknown"
)

// Label is the board text for the freshness state.
func (f Freshness) Label() string {
	switch f {
	case FreshnessFresh:
		return "최신"
	case FreshnessStale:
		return "오래됨"
	default:
		return LabelUnknown
	}
}

// Decode turns one mirror line into quotes. A book or trade line yields one
// quote per record, so a multi-record trade frame yields several. A resync
// line yields one stale quote that marks the symbol. A frame_error line is
// decoded only when its whole raw frame parses; otherwise Decode returns an
// error and the caller counts and skips it.
func Decode(line []byte) ([]Quote, error) {
	var record lineRecord
	if err := json.Unmarshal(line, &record); err != nil {
		return nil, fmt.Errorf("kistape: decode line: %v", err)
	}
	if record.ReceivedAt.IsZero() {
		return nil, errors.New("kistape: line has no received_at")
	}
	switch record.Kind {
	case "book", "trade", "frame_error":
		return decodeFrame(record)
	case "resync":
		if record.Symbol == "" {
			return nil, errors.New("kistape: resync line has no symbol")
		}
		return []Quote{{
			Kind:            KindResync,
			Market:          record.Market,
			Symbol:          record.Symbol,
			Venue:           record.Venue,
			Session:         record.Session,
			SessionLabel:    SessionLabel(record.Session),
			Source:          Source,
			FirstReceivedAt: record.ReceivedAt,
			Freshness:       FreshnessStale,
			Stale:           true,
		}}, nil
	default:
		return nil, fmt.Errorf("kistape: unknown line kind %q", record.Kind)
	}
}

// lineRecord is the JSONL line fillwire mirrors.
type lineRecord struct {
	Kind         string            `json:"kind"`
	ReceivedAt   time.Time         `json:"received_at"`
	Session      string            `json:"session"`
	Market       string            `json:"market"`
	Venue        string            `json:"venue"`
	TR           string            `json:"tr"`
	Symbol       string            `json:"symbol"`
	ProviderTime map[string]string `json:"provider_time"`
	Raw          string            `json:"raw"`
	Reason       string            `json:"reason"`
}

// decodeFrame splits one raw KIS frame and decodes every record.
//
//	<encrypted flag>|<tr_id>|<record count>|<record>^<record>^…
func decodeFrame(record lineRecord) ([]Quote, error) {
	text := strings.TrimRight(record.Raw, "\r\n")
	parts := strings.SplitN(text, "|", 4)
	if len(parts) != 4 || (parts[0] != "0" && parts[0] != "1") || parts[1] == "" {
		return nil, fmt.Errorf("kistape: malformed frame header")
	}
	tr := parts[1]
	if parts[0] == "1" {
		return nil, fmt.Errorf("kistape: encrypted frame %q", tr)
	}
	count, err := strconv.Atoi(parts[2])
	if err != nil || count <= 0 {
		return nil, fmt.Errorf("kistape: frame %q has record count %q", tr, parts[2])
	}
	fields := strings.Split(parts[3], "^")
	if len(fields)%count != 0 {
		return nil, fmt.Errorf("kistape: frame %q has %d fields for %d records", tr, len(fields), count)
	}
	width := len(fields) / count
	venue := record.Venue
	if venue == "" {
		venue = venueOf(tr)
	}
	quotes := make([]Quote, 0, count)
	for i := range count {
		fields := fields[i*width : (i+1)*width]
		var quote Quote
		switch tr {
		case TRKRXBook, TRNXTBook:
			quote, err = decodeBook(tr, venue, width, fields)
			quote.Kind = KindBook
		case TRKRXTrade, TRNXTTrade:
			quote, err = decodeTrade(venue, width, fields)
			quote.Kind = KindTrade
		default:
			return nil, fmt.Errorf("kistape: unsupported transaction %q", tr)
		}
		if err != nil {
			return nil, fmt.Errorf("kistape: %s record %d: %v", tr, i, err)
		}
		quote.Market, quote.Session = record.Market, record.Session
		quote.SessionLabel = SessionLabel(record.Session)
		quote.Source = Source
		quote.FirstReceivedAt = record.ReceivedAt
		quote.ProviderTime, err = providerTime(fields[recordHour], record.ReceivedAt)
		if err != nil {
			return nil, fmt.Errorf("kistape: %s record %d: %v", tr, i, err)
		}
		quotes = append(quotes, quote)
	}
	return quotes, nil
}

func decodeBook(tr, venue string, width int, fields []string) (Quote, error) {
	if width < bookMinWidth {
		return Quote{}, fmt.Errorf("book has %d fields, want at least %d", width, bookMinWidth)
	}
	if tr == TRNXTBook && width != nxtBookWidthLive && width != nxtBookWidthSample {
		return Quote{}, fmt.Errorf("NXT book has %d fields, want %d or %d", width, nxtBookWidthLive, nxtBookWidthSample)
	}
	quote := Quote{Venue: venue, Symbol: fields[bookSymbol]}
	if quote.Symbol == "" {
		return Quote{}, errors.New("empty symbol")
	}
	askPrice, err := field(fields, bookAsk1)
	if err != nil {
		return Quote{}, err
	}
	bidPrice, err := field(fields, bookBid1)
	if err != nil {
		return Quote{}, err
	}
	askQty, err := field(fields, bookAskQty1)
	if err != nil {
		return Quote{}, err
	}
	bidQty, err := field(fields, bookBidQty1)
	if err != nil {
		return Quote{}, err
	}
	if askPrice != 0 || askQty != 0 {
		quote.BestAsk = &Level{Price: askPrice, Qty: askQty}
	}
	if bidPrice != 0 || bidQty != 0 {
		quote.BestBid = &Level{Price: bidPrice, Qty: bidQty}
	}
	if _, err := field(fields, bookTotalAsk); err != nil {
		return Quote{}, err
	}
	if _, err := field(fields, bookTotalBid); err != nil {
		return Quote{}, err
	}
	// The trailing expected-execution fields are read only where their
	// positions are documented: the KRX frame and the 65-field NXT sample.
	documented := tr == TRKRXBook || (tr == TRNXTBook && width == nxtBookWidthSample)
	if documented && width >= bookAntcMinWidth {
		price, err := field(fields, bookAntcPrice)
		if err != nil {
			return Quote{}, err
		}
		change, err := field(fields, bookAntcChange)
		if err != nil {
			return Quote{}, err
		}
		if price > 0 {
			quote.Price = price
			quote.ChangeSign = fields[bookAntcSign]
			quote.Change = signedChange(change, quote.ChangeSign)
			quote.ChangePercent = fields[bookAntcPercent]
		}
	}
	return quote, nil
}

func decodeTrade(venue string, width int, fields []string) (Quote, error) {
	if width < tradeMinWidth {
		return Quote{}, fmt.Errorf("trade has %d fields, want at least %d", width, tradeMinWidth)
	}
	quote := Quote{Venue: venue, Symbol: fields[tradeSymbol]}
	if quote.Symbol == "" {
		return Quote{}, errors.New("empty symbol")
	}
	switch fields[tradeSideCode] {
	case "1", "3", "5":
	default:
		return Quote{}, fmt.Errorf("CCLD_DVSN %q", fields[tradeSideCode])
	}
	price, err := field(fields, tradePrice)
	if err != nil {
		return Quote{}, err
	}
	volume, err := field(fields, tradeQty)
	if err != nil {
		return Quote{}, err
	}
	if price <= 0 {
		return Quote{}, fmt.Errorf("price %d", price)
	}
	if volume <= 0 {
		return Quote{}, fmt.Errorf("volume %d", volume)
	}
	change, err := field(fields, tradeChange)
	if err != nil {
		return Quote{}, err
	}
	quote.Price = price
	quote.ChangeSign = fields[tradeSign]
	quote.Change = signedChange(change, quote.ChangeSign)
	quote.ChangePercent = fields[tradePercent]
	quote.TradePrice = price
	quote.TradeVolume = volume
	return quote, nil
}

// providerTime resolves an HHMMSS provider clock to the line's KST date. The
// domestic book and trade frames carry no business date of their own.
func providerTime(raw string, received time.Time) (ProviderTime, error) {
	if len(raw) != 6 {
		return ProviderTime{}, fmt.Errorf("hour %q", raw)
	}
	for _, c := range raw {
		if c < '0' || c > '9' {
			return ProviderTime{}, fmt.Errorf("hour %q", raw)
		}
	}
	hour, _ := strconv.Atoi(raw[0:2])
	minute, _ := strconv.Atoi(raw[2:4])
	second, _ := strconv.Atoi(raw[4:6])
	if hour > 23 || minute > 59 || second > 59 {
		return ProviderTime{}, fmt.Errorf("hour %q out of range", raw)
	}
	local := received.In(kst)
	return ProviderTime{
		Raw:  raw,
		Time: time.Date(local.Year(), local.Month(), local.Day(), hour, minute, second, 0, kst),
	}, nil
}

var kst = markettime.KST

func venueOf(tr string) string {
	switch tr {
	case TRKRXBook, TRKRXTrade:
		return VenueKRX
	case TRNXTBook, TRNXTTrade:
		return VenueNXT
	default:
		return ""
	}
}

// field parses one integer field. KIS sends an empty field for a level that
// does not exist yet; that is zero, not an error.
func field(fields []string, index int) (int64, error) {
	if index >= len(fields) {
		return 0, fmt.Errorf("record has %d fields, want field %d", len(fields), index)
	}
	value := fields[index]
	if value == "" {
		return 0, nil
	}
	number, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("field %d %q is not an integer", index, value)
	}
	return number, nil
}

// signedChange applies the KIS change sign (1·2 up, 3 flat, 4·5 down) to the
// change magnitude.
func signedChange(value int64, sign string) int64 {
	if value < 0 {
		value = -value
	}
	switch sign {
	case "1", "2":
		return value
	case "4", "5":
		return -value
	default:
		return 0
	}
}
