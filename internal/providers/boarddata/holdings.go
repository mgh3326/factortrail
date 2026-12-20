package boarddata

import (
	"bytes"
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"time"

	"github.com/mgh3326/factortrail/internal/holdings"
)

const latestHoldingsSQL = `
SELECT DISTINCT ON (broker, account, market)
       broker, right(account, 6), observed_at, holdings
FROM review.candidate_scoring_holdings
WHERE market = $1 AND observed_at <= $2
ORDER BY broker, account, market, observed_at DESC, created_at DESC, id DESC`

func (p *Postgres) ReadLatestHoldings(ctx context.Context, market string, asOf time.Time) (holdings.Snapshot, error) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	rows, err := p.pool.Query(ctx, latestHoldingsSQL, market, asOf)
	if err != nil {
		return holdings.Snapshot{}, err
	}
	defer rows.Close()
	return scanHoldings(rows)
}

type holdingsRows interface {
	Next() bool
	Scan(...any) error
	Err() error
}

func scanHoldings(rows holdingsRows) (holdings.Snapshot, error) {
	var snapshot holdings.Snapshot
	for rows.Next() {
		var account holdings.Account
		var suffix string
		var raw []byte
		if err := rows.Scan(&account.Broker, &suffix, &account.ObservedAt, &raw); err != nil {
			return holdings.Snapshot{}, err
		}
		raw = bytes.TrimSpace(raw)
		var entries []json.RawMessage
		if len(raw) == 0 || raw[0] != '[' || json.Unmarshal(raw, &entries) != nil {
			snapshot.Skipped++
			continue
		}
		account.Label = account.Broker + "-" + suffix
		account.Rows = make([]holdings.Row, 0, len(entries))
		for _, entry := range entries {
			row, ok := parseHolding(entry)
			if !ok {
				snapshot.Skipped++
				continue
			}
			account.Rows = append(account.Rows, row)
		}
		snapshot.Accounts = append(snapshot.Accounts, account)
	}
	if err := rows.Err(); err != nil {
		return holdings.Snapshot{}, err
	}
	return snapshot, nil
}

func parseHolding(raw json.RawMessage) (holdings.Row, bool) {
	var entry struct {
		Symbol      string          `json:"symbol"`
		Quantity    json.RawMessage `json:"quantity"`
		AverageCost json.RawMessage `json:"average_cost"`
		Mark        json.RawMessage `json:"mark"`
		MarkAsOf    string          `json:"mark_asof"`
		Currency    string          `json:"currency"`
	}
	if err := json.Unmarshal(raw, &entry); err != nil {
		return holdings.Row{}, false
	}
	quantity := holdingDecimal(entry.Quantity)
	if strings.TrimSpace(entry.Symbol) == "" || quantity == "" {
		return holdings.Row{}, false
	}
	return holdings.Row{
		Symbol: entry.Symbol, Quantity: quantity, AverageCost: holdingDecimal(entry.AverageCost),
		Mark: holdingDecimal(entry.Mark), MarkAsOf: entry.MarkAsOf, Currency: entry.Currency,
	}, true
}

var decimalPattern = regexp.MustCompile(`^[+-]?(?:[0-9]+(?:\.[0-9]+)?|\.[0-9]+)(?:[eE][+-]?[0-9]+)?$`)

// holdingDecimal accepts numeric JSON and quoted decimals without a float conversion.
func holdingDecimal(raw json.RawMessage) string {
	value := string(raw)
	if len(raw) > 0 && raw[0] == '"' && json.Unmarshal(raw, &value) != nil {
		return ""
	}
	if !decimalPattern.MatchString(value) {
		return ""
	}
	return value
}
