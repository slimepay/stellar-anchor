package withdrawal

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"testing"

	"aidmedium/stellar-anchor/internal/chain"
	"aidmedium/stellar-anchor/internal/money"
	"aidmedium/stellar-anchor/internal/sap"

	"github.com/stretchr/testify/assert"
)

// legacyCheckFunds is the Tranche 1 funds check, kept so TestFundsCheckUnchanged
// can show the shared check gives the same answers. It
// compares the payment SAP matched with what was asked for and with
// the ledger. It returns a description of the first problem found.
func (p *Processor) legacyCheckFunds(ctx context.Context, tx *sap.Transaction, w *Withdrawal) (string, error) {
	if tx.AmountIn == nil || !money.Equal(tx.AmountIn.Amount, w.AmountIn) || tx.AmountIn.Asset != w.Asset {
		return "amount_in in SAP does not match the requested amount", nil
	}
	if len(tx.StellarTransactions) == 0 {
		return "SAP reports no Stellar payment", nil
	}

	received := new(big.Rat)
	for _, st := range tx.StellarTransactions {
		onLedger, err := p.chain.Transaction(ctx, st.ID)
		if errors.Is(err, chain.ErrNotFound) {
			return "Stellar transaction " + st.ID + " is not on the ledger", nil
		}
		if err != nil {
			return "", err
		}
		if !onLedger.Successful {
			return "Stellar transaction " + st.ID + " failed", nil
		}
		if w.StellarMemo != "" && onLedger.Memo != w.StellarMemo {
			return "Stellar transaction " + st.ID + " has the wrong memo", nil
		}
		for _, pay := range onLedger.Payments {
			if pay.To != p.distribution || pay.Asset != w.Asset {
				continue
			}
			amt, err := money.Parse(pay.Amount)
			if err != nil {
				return "", err
			}
			received.Add(received, amt)
		}
	}
	expected, err := money.Parse(w.AmountIn)
	if err != nil {
		return "", err
	}
	if received.Cmp(expected) != 0 {
		return fmt.Sprintf("received %s on the ledger, expected %s", received.FloatString(assetDecimals), w.AmountIn), nil
	}
	return "", nil
}

func TestFundsCheckUnchanged(t *testing.T) {
	cases := map[string]func(e *env){
		"matching payment":      func(e *env) {},
		"no amount_in":          func(e *env) { e.platform.txs["tx-1"].AmountIn = nil },
		"amount_in differs":     func(e *env) { e.platform.txs["tx-1"].AmountIn.Amount = "9" },
		"asset differs":         func(e *env) { e.platform.txs["tx-1"].AmountIn.Asset = AssetXLM },
		"no stellar tx":         func(e *env) { e.platform.txs["tx-1"].StellarTransactions = nil },
		"not on ledger":         func(e *env) { delete(e.chain.txs, "hash-tx-1") },
		"failed on ledger":      func(e *env) { e.chain.txs["hash-tx-1"].Successful = false },
		"wrong memo":            func(e *env) { e.chain.txs["hash-tx-1"].Memo = "999" },
		"short payment":         func(e *env) { e.chain.txs["hash-tx-1"].Payments[0].Amount = "9.9999999" },
		"paid elsewhere":        func(e *env) { e.chain.txs["hash-tx-1"].Payments[0].To = "GOTHER" },
		"paid in another asset": func(e *env) { e.chain.txs["hash-tx-1"].Payments[0].Asset = AssetXLM },
		"split across two ops":  func(e *env) { splitPayment(e) },
		"bad amount on ledger":  func(e *env) { e.chain.txs["hash-tx-1"].Payments[0].Amount = "1e3" },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			e := newEnv(incomplete("tx-1", "24", assetUSDC))
			startAndFund(t, e, "tx-1", "10")
			mutate(e)
			tx := e.platform.txs["tx-1"]
			w := e.store.m["tx-1"]

			oldProblem, oldErr := e.proc.legacyCheckFunds(ctx, tx, &w)
			newProblem, newErr := e.proc.checkFunds(ctx, tx, &w)
			assert.Equal(t, oldProblem, newProblem)
			assert.Equal(t, oldErr != nil, newErr != nil)
		})
	}
}

func splitPayment(e *env) {
	ltx := e.chain.txs["hash-tx-1"]
	first := ltx.Payments[0]
	first.Amount = "4"
	second := first
	second.Amount = "6"
	ltx.Payments = []chain.Payment{first, second}
}
