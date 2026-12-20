// Package holdings defines the broker snapshot shared by the board and MCP.
package holdings

import (
	"context"
	"time"
)

type Reader interface {
	ReadLatestHoldings(ctx context.Context, market string, asOf time.Time) (Snapshot, error)
}

type Snapshot struct {
	Accounts []Account
	Skipped  int
}

type Account struct {
	Broker     string
	Label      string
	ObservedAt time.Time
	Rows       []Row
}

type Row struct {
	Symbol      string `json:"symbol"`
	Quantity    string `json:"quantity"`
	AverageCost string `json:"average_cost,omitempty"`
	Mark        string `json:"mark,omitempty"`
	MarkAsOf    string `json:"mark_asof,omitempty"`
	Currency    string `json:"currency,omitempty"`
}
