package quote

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"time"

	"aidmedium/stellar-anchor/internal/money"

	"github.com/google/uuid"
)

const (
	TypeIndicative = "indicative"
	TypeFirm       = "firm"

	assetDecimals    = 7
	ngnDecimals      = 2
	priceDecimals    = 12
	minimumNGNPayout = "100"
)

// UserError is a problem with the request, returned to the wallet as is.
type UserError struct{ Msg string }

func (e *UserError) Error() string { return e.Msg }

func userErr(format string, args ...any) error {
	return &UserError{fmt.Sprintf(format, args...)}
}

// Request asks for a price. Exactly one of SellAmount and BuyAmount is set.
type Request struct {
	Type        string
	SellAsset   string
	BuyAsset    string
	SellAmount  string
	BuyAmount   string
	ClientID    string
	ExpireAfter time.Time
	// GrossBuyAmount prices a checkout where the merchant pays the fee: the
	// sender pays this much naira's worth, and the fee comes out of what is
	// received. Use it instead of SellAmount and BuyAmount.
	GrossBuyAmount string
	// Reference ties the quote to what it pays for, such as a checkout order.
	Reference string
}

type FeeDetail struct {
	Name        string `json:"name" bson:"name"`
	Description string `json:"description,omitempty" bson:"description,omitempty"`
	Amount      string `json:"amount" bson:"amount"`
}

// Quote is a priced request. A firm quote also has an ID and an expiry and is
// stored, so the payout can be checked against it later.
type Quote struct {
	ID            string
	Type          string
	SellAsset     string
	SellAmount    string
	BuyAsset      string
	BuyAmount     string
	Price         string
	FeeTotal      string
	FeeAsset      string
	FeeDetails    []FeeDetail
	Rate          string
	RateSource    string
	RateFetchedAt time.Time
	ExpiresAt     time.Time
	ClientID      string
	Reference     string
	TransactionID string
	CreatedAt     time.Time
}

// Expired reports whether the quote has expired at t.
func (q *Quote) Expired(t time.Time) bool {
	return !q.ExpiresAt.IsZero() && !t.Before(q.ExpiresAt)
}

// Fee is the pricing: a percentage of the sell amount plus a fixed US dollar
// amount, converted to naira at the USDC rate.
type Fee struct {
	Percent  *big.Rat
	FixedUSD *big.Rat
}

type Service struct {
	rates *Rates
	fee   Fee
	store Store
	ttl   time.Duration
	now   func() time.Time
}

func NewService(rates *Rates, fee Fee, store Store, ttl time.Duration) *Service {
	if fee.Percent == nil {
		fee.Percent = new(big.Rat)
	}
	if fee.FixedUSD == nil {
		fee.FixedUSD = new(big.Rat)
	}
	return &Service{rates: rates, fee: fee, store: store, ttl: ttl, now: time.Now}
}

// Price answers an indicative or firm request. A firm quote is stored.
func (s *Service) Price(ctx context.Context, req Request) (*Quote, error) {
	if req.Type != TypeIndicative && req.Type != TypeFirm {
		return nil, userErr("type must be indicative or firm")
	}
	if req.BuyAsset != AssetNGN || !s.rates.Supported(req.SellAsset) {
		return nil, userErr("only USDC and XLM to %s are quoted", AssetNGN)
	}
	amounts := 0
	for _, a := range []string{req.SellAmount, req.BuyAmount, req.GrossBuyAmount} {
		if a != "" {
			amounts++
		}
	}
	if amounts != 1 {
		return nil, userErr("give exactly one of sell_amount and buy_amount")
	}

	rate, err := s.rates.Rate(ctx, req.SellAsset)
	if err != nil {
		return nil, err
	}
	if req.GrossBuyAmount != "" {
		gross, err := money.Parse(req.GrossBuyAmount)
		if err != nil || gross.Sign() <= 0 || money.Decimals(req.GrossBuyAmount) > ngnDecimals {
			return nil, userErr("the order amount must be a positive naira amount")
		}
		req.SellAmount = money.FormatUp(new(big.Rat).Quo(gross, rate.NGNPerUnit), assetDecimals)
		req.BuyAmount = ""
	}
	fixedNGN := new(big.Rat)
	if s.fee.FixedUSD.Sign() > 0 {
		usdc, err := s.rates.Rate(ctx, s.rates.USDCAsset)
		if err != nil {
			return nil, err
		}
		fixedNGN.Mul(s.fee.FixedUSD, usdc.NGNPerUnit)
	}

	q, err := s.amounts(req, rate.NGNPerUnit, fixedNGN)
	if err != nil {
		return nil, err
	}
	now := s.now().UTC()
	q.Type = req.Type
	q.Rate = rate.NGNPerUnit.FloatString(assetDecimals)
	q.RateSource = rate.Source
	q.RateFetchedAt = rate.FetchedAt
	q.ClientID = req.ClientID
	q.Reference = req.Reference
	q.CreatedAt = now

	if req.Type == TypeIndicative {
		return q, nil
	}
	q.ID = uuid.NewString()
	q.ExpiresAt = now.Add(s.ttl).Truncate(time.Second)
	if !req.ExpireAfter.IsZero() && req.ExpireAfter.After(q.ExpiresAt) {
		return nil, userErr("quotes are held for at most %s", s.ttl)
	}
	if err := s.store.Create(ctx, q); err != nil {
		return nil, err
	}
	return q, nil
}

// amounts prices the request at rate naira per unit. The fee is charged in the
// sell asset: a percentage of the sell amount plus the fixed part.
func (s *Service) amounts(req Request, rate, fixedNGN *big.Rat) (*Quote, error) {
	one := big.NewRat(1, 1)
	fixed := money.Round(new(big.Rat).Quo(fixedNGN, rate), assetDecimals, true)
	var sell, net, pct *big.Rat

	if req.SellAmount != "" {
		v, err := money.Parse(req.SellAmount)
		if err != nil || v.Sign() <= 0 {
			return nil, userErr("sell_amount must be a positive amount")
		}
		if money.Decimals(req.SellAmount) > assetDecimals {
			return nil, userErr("sell_amount can have at most %d decimal places", assetDecimals)
		}
		sell = v
		pct = money.Round(new(big.Rat).Mul(sell, s.fee.Percent), assetDecimals, true)
		net = new(big.Rat).Sub(sell, new(big.Rat).Add(pct, fixed))
		if net.Sign() <= 0 {
			return nil, userErr("the amount does not cover the fee")
		}
	} else {
		b, err := money.Parse(req.BuyAmount)
		if err != nil || b.Sign() <= 0 {
			return nil, userErr("buy_amount must be a positive amount")
		}
		if money.Decimals(req.BuyAmount) > ngnDecimals {
			return nil, userErr("buy_amount can have at most %d decimal places", ngnDecimals)
		}
		net = money.Round(new(big.Rat).Quo(b, rate), assetDecimals, true)
		gross := new(big.Rat).Quo(new(big.Rat).Add(net, fixed), new(big.Rat).Sub(one, s.fee.Percent))
		sell = money.Round(gross, assetDecimals, true)
		pct = new(big.Rat).Sub(sell, new(big.Rat).Add(net, fixed))
	}

	buy := money.Round(new(big.Rat).Mul(net, rate), ngnDecimals, false)
	if req.BuyAmount != "" {
		// net was rounded up, so it always buys at least what was asked for.
		buy, _ = money.Parse(req.BuyAmount)
	}
	min, _ := money.Parse(minimumNGNPayout)
	if buy.Cmp(min) < 0 {
		return nil, userErr("the naira amount must be at least NGN %s", minimumNGNPayout)
	}

	total := new(big.Rat).Add(pct, fixed)
	q := &Quote{
		SellAsset:  req.SellAsset,
		SellAmount: money.Format(sell, assetDecimals),
		BuyAsset:   AssetNGN,
		BuyAmount:  money.Format(buy, ngnDecimals),
		Price:      money.Format(new(big.Rat).Quo(net, buy), priceDecimals),
		FeeTotal:   money.Format(total, assetDecimals),
		FeeAsset:   req.SellAsset,
	}
	if pct.Sign() > 0 {
		q.FeeDetails = append(q.FeeDetails, FeeDetail{Name: "Service fee", Description: "percentage of the amount sent", Amount: money.Format(pct, assetDecimals)})
	}
	if fixed.Sign() > 0 {
		q.FeeDetails = append(q.FeeDetails, FeeDetail{Name: "Transaction fee", Description: "fixed fee per transaction", Amount: money.Format(fixed, assetDecimals)})
	}
	return q, nil
}

// Get returns a stored firm quote.
func (s *Service) Get(ctx context.Context, id string) (*Quote, error) {
	return s.store.Get(ctx, id)
}

// Use ties a firm quote to the transaction paying it. A quote serves one
// transaction only, and is refused once expired.
func (s *Service) Use(ctx context.Context, id, transactionID string) (*Quote, error) {
	q, err := s.store.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if q.TransactionID == transactionID {
		return q, nil
	}
	if q.Expired(s.now()) {
		return nil, ErrExpired
	}
	if err := s.store.Bind(ctx, id, transactionID); err != nil {
		return nil, err
	}
	q.TransactionID = transactionID
	return q, nil
}

var (
	ErrNotFound = errors.New("quote not found")
	ErrExpired  = &UserError{"this quote has expired, get a new one"}
	ErrUsed     = &UserError{"this quote has already been used"}
)

// Rate is the naira per unit the next quote for asset will start from, before
// fees. The SEP-24 form uses it to preview the amount.
func (s *Service) Rate(ctx context.Context, asset string) (string, error) {
	r, err := s.rates.Rate(ctx, asset)
	if err != nil {
		return "", err
	}
	return r.NGNPerUnit.FloatString(ngnDecimals), nil
}
