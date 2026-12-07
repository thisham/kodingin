// Package credit describes the account balance and spend reported by the provider's management API.
package credit

import (
	"context"
	"errors"
)

// ErrNoKey means the management API key is missing, unknown, revoked or expired.
var ErrNoKey = errors.New("management API key missing or rejected")

// Balance is the prepaid AI balance. Amounts are in Report.Currency.
type Balance struct {
	Balance    float64 // topped up minus spent
	Held       float64 // reserved by running requests
	FreeCredit float64 // promotional credit, spent first
	Available  float64 // Balance + FreeCredit - Held
	Wallet     float64 // account wallet that tops up the balance
}

// ModelSpend is one model's totals for the current month.
type ModelSpend struct {
	Model                 string
	Requests              int64
	Input, Cached, Output int64
	Charge, Saved         float64
}

// Period is the totals for the last Days days.
type Period struct {
	Days                  int
	Requests, Errors      int64
	Input, Cached, Output int64
	Charge                float64
}

// Report is what /usage-credit shows.
type Report struct {
	Currency    string
	Balance     *Balance // nil when the key cannot read the balance
	BalanceNote string   // why Balance is nil
	MonthCharge float64
	MonthSaved  float64
	MonthModels []ModelSpend
	Period      *Period // nil when unavailable
}

// Reader fetches a Report.
type Reader interface {
	Credit(ctx context.Context) (Report, error)
}
