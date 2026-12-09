package checkout

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"time"

	"aidmedium/stellar-anchor/internal/audit"
	"aidmedium/stellar-anchor/internal/customer"
	"aidmedium/stellar-anchor/internal/money"
	"aidmedium/stellar-anchor/internal/withdrawal"
)

// PayeeAccount is the customer account a merchant's payee is stored under. It
// can never be a Stellar address, so no wallet can sign in as a payee.
func PayeeAccount(merchantID string) string { return "merchant:" + merchantID }

// Order is a checkout bound to the SEP-24 transaction paying it.
type Order struct {
	OrderID       string
	MerchantID    string
	MerchantName  string
	AmountNGN     string
	Asset         string
	TransactionID string
	Shopper       string
	BoundAt       time.Time
}

// UserError is shown to the shopper as is.
type UserError struct{ Msg string }

func (e *UserError) Error() string { return e.Msg }

var (
	ErrNotFound      = errors.New("no checkout for this transaction")
	ErrOrderTaken    = &UserError{"this order is already being paid"}
	ErrPayeeNotReady = &UserError{"this merchant cannot take Stellar payments yet"}
)

type Store interface {
	// Bind records the order against the transaction. It fails with
	// ErrOrderTaken if either is already bound to something else.
	Bind(ctx context.Context, o *Order) error
	ForTransaction(ctx context.Context, txID string) (*Order, error)
	// MerchantTotalSince sums the naira of the merchant's orders bound since t.
	MerchantTotalSince(ctx context.Context, merchantID string, t time.Time) (*big.Rat, error)
}

type Customers interface {
	Lookup(ctx context.Context, account, memo string) (*customer.Customer, error)
}

type Limits struct {
	PerCheckout *big.Rat
	PerDay      *big.Rat
}

type Service struct {
	verifier  *Verifier
	store     Store
	customers Customers
	limits    Limits
	assets    map[string]string
	audit     audit.Logger
	now       func() time.Time
}

// NewService maps the order's asset codes to the SEP-38 asset ids the
// transactions use.
func NewService(v *Verifier, store Store, customers Customers, limits Limits, usdcAsset string, auditLog audit.Logger) *Service {
	return &Service{
		verifier: v, store: store, customers: customers, limits: limits,
		assets: map[string]string{"USDC": usdcAsset, "XLM": withdrawal.AssetXLM},
		audit:  auditLog, now: time.Now,
	}
}

// Bind checks an order token and binds the order to the transaction, once.
// asset is the asset the wallet is withdrawing and shopper the signing account.
func (s *Service) Bind(ctx context.Context, token, txID, asset, shopper string) (*Order, error) {
	claims, err := s.verifier.Verify(token)
	if err != nil {
		return nil, &UserError{err.Error()}
	}
	if s.assets[claims.Asset] != asset {
		return nil, &UserError{fmt.Sprintf("this order is paid in %s, choose %s in your wallet", claims.Asset, claims.Asset)}
	}
	if existing, err := s.store.ForTransaction(ctx, txID); err == nil {
		if existing.OrderID != claims.OrderID {
			return nil, ErrOrderTaken
		}
		return existing, nil
	} else if !errors.Is(err, ErrNotFound) {
		return nil, err
	}
	if _, err := s.Payee(ctx, claims.MerchantID); err != nil {
		return nil, err
	}
	if err := s.checkLimits(ctx, claims); err != nil {
		return nil, err
	}

	o := &Order{
		OrderID: claims.OrderID, MerchantID: claims.MerchantID, MerchantName: claims.MerchantName,
		AmountNGN: money.Format(amount(claims), 2), Asset: asset, TransactionID: txID, Shopper: shopper,
		BoundAt: s.now().UTC(),
	}
	if err := s.store.Bind(ctx, o); err != nil {
		return nil, err
	}
	s.audit.Record(ctx, audit.Entry{Action: "checkout.bound", TransactionID: txID, Detail: map[string]string{
		"order_id": o.OrderID, "merchant_id": o.MerchantID, "amount_ngn": o.AmountNGN, "shopper": shopper,
	}})
	return o, nil
}

func (s *Service) checkLimits(ctx context.Context, c *Claims) error {
	amt := amount(c)
	if s.limits.PerCheckout != nil && s.limits.PerCheckout.Sign() > 0 && amt.Cmp(s.limits.PerCheckout) > 0 {
		return &UserError{"this order is above the testnet checkout limit of NGN " + s.limits.PerCheckout.FloatString(0)}
	}
	if s.limits.PerDay == nil || s.limits.PerDay.Sign() == 0 {
		return nil
	}
	now := s.now().UTC()
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	total, err := s.store.MerchantTotalSince(ctx, c.MerchantID, day)
	if err != nil {
		return err
	}
	if new(big.Rat).Add(total, amt).Cmp(s.limits.PerDay) > 0 {
		return &UserError{"this merchant has reached its daily testnet checkout limit"}
	}
	return nil
}

// ForTransaction returns the order bound to the transaction.
func (s *Service) ForTransaction(ctx context.Context, txID string) (*Order, error) {
	return s.store.ForTransaction(ctx, txID)
}

// Bound reports whether the transaction pays a checkout order.
func (s *Service) Bound(ctx context.Context, txID string) bool {
	_, err := s.store.ForTransaction(ctx, txID)
	return err == nil
}

// Payee returns where the merchant's naira goes. The payee must have passed
// the same Dojah check as any withdrawal customer.
func (s *Service) Payee(ctx context.Context, merchantID string) (*withdrawal.Payee, error) {
	c, err := s.customers.Lookup(ctx, PayeeAccount(merchantID), "")
	if errors.Is(err, customer.ErrNotFound) {
		return nil, ErrPayeeNotReady
	}
	if err != nil {
		return nil, err
	}
	if c.Status != customer.StatusAccepted || c.Fields["bank_number"] == "" || c.Fields["bank_account_number"] == "" {
		return nil, ErrPayeeNotReady
	}
	return &withdrawal.Payee{
		CustomerID:    c.ID,
		BankCode:      c.Fields["bank_number"],
		AccountNumber: c.Fields["bank_account_number"],
		MerchantID:    merchantID,
	}, nil
}
