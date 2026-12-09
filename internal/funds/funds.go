// Package funds checks SAP's view of an incoming payment against the ledger.
// The withdrawal processor, the SEP-31 processor and the reconciler all ask
// the same question, so they share this one answer.
package funds

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"time"

	"aidmedium/stellar-anchor/internal/chain"
	"aidmedium/stellar-anchor/internal/money"
	"aidmedium/stellar-anchor/internal/sap"
)

const assetDecimals = 7

// Expected is what the Business Server asked the sender to pay.
type Expected struct {
	Asset  string
	Amount string
	// Memo is the memo SAP gave the sender. When empty the memo is not checked.
	Memo string
}

// Checker reads the ledger to confirm payments to one distribution account.
type Checker struct {
	Chain        chain.Reader
	Distribution string
}

// Result is the outcome of a check. Problem is empty when the funds match.
type Result struct {
	Problem string
	// ClosedAt is the latest ledger close time among the matched Stellar
	// transactions. It is zero when the check stopped before reading them.
	ClosedAt time.Time
}

// Check compares the payment SAP matched with what was asked for and with the
// ledger. It returns a description of the first problem found.
func (c Checker) Check(ctx context.Context, tx *sap.Transaction, want Expected) (Result, error) {
	if tx.AmountIn == nil || !money.Equal(tx.AmountIn.Amount, want.Amount) || tx.AmountIn.Asset != want.Asset {
		return Result{Problem: "amount_in in SAP does not match the requested amount"}, nil
	}
	if len(tx.StellarTransactions) == 0 {
		return Result{Problem: "SAP reports no Stellar payment"}, nil
	}

	var res Result
	received := new(big.Rat)
	for _, st := range tx.StellarTransactions {
		onLedger, err := c.Chain.Transaction(ctx, st.ID)
		if errors.Is(err, chain.ErrNotFound) {
			return Result{Problem: "Stellar transaction " + st.ID + " is not on the ledger"}, nil
		}
		if err != nil {
			return Result{}, err
		}
		if !onLedger.Successful {
			return Result{Problem: "Stellar transaction " + st.ID + " failed"}, nil
		}
		if want.Memo != "" && onLedger.Memo != want.Memo {
			return Result{Problem: "Stellar transaction " + st.ID + " has the wrong memo"}, nil
		}
		if onLedger.ClosedAt.After(res.ClosedAt) {
			res.ClosedAt = onLedger.ClosedAt
		}
		for _, pay := range onLedger.Payments {
			if pay.To != c.Distribution || pay.Asset != want.Asset {
				continue
			}
			amt, err := money.Parse(pay.Amount)
			if err != nil {
				return Result{}, err
			}
			received.Add(received, amt)
		}
	}
	expected, err := money.Parse(want.Amount)
	if err != nil {
		return Result{}, err
	}
	if received.Cmp(expected) != 0 {
		res.Problem = fmt.Sprintf("received %s on the ledger, expected %s", received.FloatString(assetDecimals), want.Amount)
	}
	return res, nil
}
