package sep31

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"aidmedium/stellar-anchor/internal/audit"
	"aidmedium/stellar-anchor/internal/funds"
	"aidmedium/stellar-anchor/internal/money"
	"aidmedium/stellar-anchor/internal/payout"
	"aidmedium/stellar-anchor/internal/sap"
	"aidmedium/stellar-anchor/internal/tracker"

	"github.com/rs/zerolog/log"
)

// ReconcileCompleted compares every completed SEP-31 transaction with the
// ledger and with its payout in core, as the withdrawal reconciler does.
func (p *Processor) ReconcileCompleted(ctx context.Context) {
	for page := 0; page < 20; page++ {
		txs, err := p.platform.ListTransactions(ctx, Sep, []string{sap.StatusCompleted}, page, pageSize)
		if err != nil {
			log.Error().Err(err).Msg("sep31 reconcile: failed to list transactions")
			return
		}
		for i := range txs {
			if txs[i].Kind == sap.KindReceive {
				p.reconcileOne(ctx, &txs[i])
			}
		}
		if len(txs) < pageSize {
			return
		}
	}
}

func (p *Processor) reconcileOne(ctx context.Context, tx *sap.Transaction) {
	rec, err := p.store.Get(ctx, tx.ID)
	if errors.Is(err, ErrNotFound) {
		p.alerts.Alert(ctx, "reconciliation mismatch", tx.ID+": completed in SAP but no SEP-31 record")
		return
	}
	if err != nil || rec.Reconcile != ReconcilePending {
		return
	}

	var problems []string
	res, err := p.funds().Check(ctx, tx, fundsExpected(rec))
	if err != nil {
		return
	}
	if res.Problem != "" {
		problems = append(problems, res.Problem)
	}
	if q, err := p.checkQuote(ctx, rec, res.ClosedAt, false); err != nil {
		return
	} else if q != "" {
		problems = append(problems, q)
	}
	if tx.AmountOut == nil || !money.Equal(tx.AmountOut.Amount, rec.AmountOut) {
		problems = append(problems, "amount_out in SAP does not match the SEP-31 record")
	}
	out, err := p.core.Get(ctx, tx.ID)
	switch {
	case errors.Is(err, payout.ErrNotFound):
		problems = append(problems, "no payout in core")
	case err != nil:
		return
	default:
		if out.Status != payout.StatusCompleted {
			problems = append(problems, "payout status is "+out.Status)
		}
		if !money.Equal(out.Amount, rec.AmountOut) {
			problems = append(problems, fmt.Sprintf("payout amount %s, expected %s", out.Amount, rec.AmountOut))
		}
		if out.Reference != tx.ExternalTransactionID {
			problems = append(problems, "payout reference does not match SAP external_transaction_id")
		}
	}

	rec.Reconcile, rec.ReconcileNote = ReconcileOK, ""
	if len(problems) > 0 {
		rec.Reconcile, rec.ReconcileNote = ReconcileMismatch, strings.Join(problems, "; ")
		p.alerts.Alert(ctx, "reconciliation mismatch", tx.ID+": "+rec.ReconcileNote)
	}
	if err := p.save(ctx, rec); err != nil {
		return
	}
	p.audit.Record(ctx, audit.Entry{Action: "reconcile." + rec.Reconcile, TransactionID: tx.ID, Detail: map[string]string{"note": rec.ReconcileNote, "sep": Sep}})
}

// KnowsMemo reports whether a payment memo belongs to a SEP-31 transaction:
// one recorded here, or an open one in SAP the loop has not recorded yet. SAP
// cannot be asked by memo, so its open transactions are listed and scanned.
func (p *Processor) KnowsMemo(ctx context.Context, memo string) (bool, error) {
	if _, err := p.store.FindByStellarMemo(ctx, memo); err == nil {
		return true, nil
	} else if !errors.Is(err, ErrNotFound) {
		return false, err
	}
	return ScanSAP(ctx, p.platform, Sep, memo)
}

// ScanSAP lists the open transactions of one SEP in SAP and reports whether
// any has the memo.
func ScanSAP(ctx context.Context, platform interface {
	ListTransactions(ctx context.Context, sep string, statuses []string, page, pageSize int) ([]sap.Transaction, error)
}, sep, memo string) (bool, error) {
	for page := 0; page < 20; page++ {
		txs, err := platform.ListTransactions(ctx, sep, tracker.Open, page, 100)
		if err != nil {
			return false, err
		}
		for _, tx := range txs {
			if tx.Memo == memo {
				return true, nil
			}
		}
		if len(txs) < 100 {
			return false, nil
		}
	}
	return false, nil
}

func fundsExpected(rec *Receive) funds.Expected {
	return funds.Expected{Asset: rec.Asset, Amount: rec.AmountIn, Memo: rec.StellarMemo}
}
