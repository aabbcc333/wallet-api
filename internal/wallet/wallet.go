// Package wallet defines the wallet's domain types and validation rules.
package wallet

import (
	"errors"
	"regexp"
)

var (
	ErrInvalid      = errors.New("invalid request")
	ErrNotFound     = errors.New("account not found")
	ErrForbidden    = errors.New("operation not permitted")
	ErrInsufficient = errors.New("insufficient funds")
	ErrOverflow     = errors.New("balance limit exceeded")
	ErrKeyConflict  = errors.New("idempotency key reused with different parameters")
	ErrBusy         = errors.New("database temporarily unavailable")
)

var (
	idPattern        = regexp.MustCompile(`^[a-f0-9]{32}$`)
	principalPattern = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)
	keyPattern       = regexp.MustCompile(`^[a-zA-Z0-9._:-]{1,128}$`)
)

func ValidID(id string) bool        { return idPattern.MatchString(id) }
func ValidPrincipal(id string) bool { return principalPattern.MatchString(id) }
func ValidKey(key string) bool      { return keyPattern.MatchString(key) }

// Actor must come from verified credentials, never a request body.
type Actor struct {
	ID         string
	CanDeposit bool
}

type Account struct {
	ID           string `json:"id"`
	BalancePaise int64  `json:"balance_paise"`
	CreatedAt    string `json:"created_at"`
}

type Balance struct {
	AccountID    string `json:"account_id"`
	BalancePaise int64  `json:"balance_paise"`
}

type Operation struct {
	ID            string `json:"id"`
	Kind          string `json:"kind"`
	FromAccountID string `json:"from_account_id,omitempty"`
	ToAccountID   string `json:"to_account_id"`
	AmountPaise   int64  `json:"amount_paise"`
	BalancePaise  *int64 `json:"balance_paise,omitempty"`
	CreatedAt     string `json:"created_at"`
}

// Command is also the canonical representation hashed for idempotency.
type Command struct {
	Kind   string `json:"kind"`
	From   string `json:"from"`
	To     string `json:"to"`
	Amount int64  `json:"amount_paise"`
}

func (c Command) Validate() error {
	switch c.Kind {
	case "create":
		if c.From != "" || c.To != "" || c.Amount != 0 {
			return ErrInvalid
		}
	case "deposit":
		if c.From != "" || !ValidID(c.To) || c.Amount <= 0 {
			return ErrInvalid
		}
	case "transfer":
		if !ValidID(c.From) || !ValidID(c.To) || c.From == c.To || c.Amount <= 0 {
			return ErrInvalid
		}
	default:
		return ErrInvalid
	}
	return nil
}

type Result struct {
	Body     []byte
	Replayed bool
}
