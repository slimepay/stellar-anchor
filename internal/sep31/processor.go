// Package sep31 runs the Business Server side of a SEP-31 receive: checking
// the receiver passed KYC, asking SAP for the partner's payment with a memo it
// generates, paying the receiver's bank account through core and reconciling.
// It has its own loop and never touches the withdrawal loop, but uses the same
// funds check, payout API and hold behaviour.
package sep31

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"strconv"
	"time"

	"aidmedium/stellar-anchor/internal/alert"
	"aidmedium/stellar-anchor/internal/audit"
	"aidmedium/stellar-anchor/internal/chain"
	"aidmedium/stellar-anchor/internal/customer"
	"aidmedium/stellar-anchor/internal/funds"
	"aidmedium/stellar-anchor/internal/money"
	"aidmedium/stellar-anchor/internal/payout"
	"aidmedium/stellar-anchor/internal/quote"
	"aidmedium/stellar-anchor/internal/sap"

	"github.com/rs/zerolog/log"
)

const (
	Sep      = "31"
	pageSize = 50
	assetNGN = "iso4217:NGN"
)

type Platform interface {
	GetTransaction(ctx context.Context, id string) (*sap.Transaction, error)
	ListTransactions(ctx context.Context, sep string, statuses []string, page, pageSize int) ([]sap.Transaction, error)
	RequestOnchainFunds(ctx context.Context, p sap.RequestOnchainFunds) (*sap.Transaction, error)
	NotifyOffchainFundsPending(ctx context.Context, id, externalID, message string) error
	NotifyOffchainFundsSent(ctx context.Context, id, externalID, message string) error
	NotifyTransactionError(ctx context.Context, id, message string) error
	NotifyTransactionOnHold(ctx context.Context, id, message string) error
}

type Customers interface {
	GetTyped(ctx context.Context, id string) (*customer.Customer, error)
}

type Quotes interface {
	Get(ctx context.Context, id string) (*quote.Quote, error)
	Price(ctx context.Context, req quote.Request) (*quote.Quote, error)
	Use(ctx context.Context, id, transactionID string) (*quote.Quote, error)
}

type Processor struct {
	platform     Platform
	store        Store
	customers    Customers
	quotes       Quotes
	core         payout.Core
	chain        chain.Reader
	alerts       alert.Alerter
	audit        audit.Logger
	distribution string
	network      string
	now          func() time.Time
	newMemo      func() string
}

func NewProcessor(platform Platform, store Store, customers Customers, quotes Quotes, core payout.Core, reader chain.Reader,
	alerts alert.Alerter, auditLog audit.Logger, distribution, network string) *Processor {
	return &Processor{platform: platform, store: store, customers: customers, quotes: quotes, core: core, chain: reader,
		alerts: alerts, audit: auditLog, distribution: distribution, network: network, now: time.Now, newMemo: randomMemo}
}

func (p *Processor) Run(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		p.Tick(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (p *Processor) Tick(ctx context.Context) {
	p.each(ctx, sap.StatusPendingReceiver, p.pendingReceiver)
	p.each(ctx, sap.StatusPendingExternal, p.checkPayout)
}

func (p *Processor) each(ctx context.Context, status string, fn func(context.Context, *sap.Transaction) error) {
	txs, err := p.platform.ListTransactions(ctx, Sep, []string{status}, 0, pageSize)
	if err != nil {
		log.Error().Err(err).Str("status", status).Msg("sep31: failed to list transactions")
		return
	}
	for i := range txs {
		tx := &txs[i]
		if tx.Kind != sap.KindReceive {
			continue
		}
		if err := fn(ctx, tx); err != nil {
			log.Error().Err(err).Str("tx", tx.ID).Str("status", status).Msg("sep31 step failed")
		}
	}
}

// pendingReceiver is both the start of a receive, before the partner is told
// where to pay, and the point the partner's payment has arrived.
func (p *Processor) pendingReceiver(ctx context.Context, tx *sap.Transaction) error {
	rec, err := p.store.Get(ctx, tx.ID)
	switch {
	case errors.Is(err, ErrNotFound):
		return p.start(ctx, tx)
	case err != nil:
		return err
	case !rec.Requested || len(tx.StellarTransactions) == 0:
		return p.request(ctx, tx, rec)
	default:
		return p.payOut(ctx, tx, rec)
	}
}

// start checks the receiver and prices the transaction, then records it with
// its memo before SAP gives the partner anything to pay.
func (p *Processor) start(ctx context.Context, tx *sap.Transaction) error {
	if tx.Customers == nil || tx.Customers.Receiver == nil || tx.Customers.Receiver.ID == "" {
		return p.fail(ctx, tx.ID, nil, "the transaction has no receiver")
	}
	recv, err := p.customers.GetTyped(ctx, tx.Customers.Receiver.ID)
	if errors.Is(err, customer.ErrNotFound) {
		return p.fail(ctx, tx.ID, nil, "the receiver is not registered")
	}
	if err != nil {
		return err
	}
	switch {
	case recv.Type != customer.TypeSep31Receiver:
		return p.fail(ctx, tx.ID, nil, "the receiver is not a sep31-receiver customer")
	case recv.Status == customer.StatusRejected:
		return p.fail(ctx, tx.ID, nil, "the receiver did not pass identity verification")
	case recv.Status != customer.StatusAccepted:
		// Still in review or missing details: wait. The stuck alert fires if it
		// sits too long.
		return nil
	}
	if tx.Customers.Sender != nil && tx.Customers.Sender.ID != "" {
		sender, err := p.customers.GetTyped(ctx, tx.Customers.Sender.ID)
		if err != nil || sender.Status != customer.StatusAccepted {
			return nil
		}
	}

	q, problem, err := p.price(ctx, tx)
	if err != nil {
		return err
	}
	if problem != "" {
		return p.fail(ctx, tx.ID, nil, problem)
	}
	name, err := p.core.ResolveAccount(ctx, recv.Fields["bank_number"], recv.Fields["bank_account_number"])
	var rejected *payout.RejectedError
	if errors.As(err, &rejected) {
		return p.fail(ctx, tx.ID, nil, "the receiver's bank account could not be verified")
	}
	if err != nil {
		return err
	}

	now := p.now().UTC()
	rec := &Receive{
		TransactionID: tx.ID, ReceiverID: recv.ID,
		Asset: q.SellAsset, AmountIn: q.SellAmount, AmountOut: q.BuyAmount, FeeTotal: q.FeeTotal, FeeAsset: q.FeeAsset, QuoteID: q.ID,
		BankCode: recv.Fields["bank_number"], AccountNumber: recv.Fields["bank_account_number"], AccountName: name,
		Reconcile: ReconcilePending, CreatedAt: now, UpdatedAt: now,
	}
	if tx.Creator != nil {
		rec.Partner = tx.Creator.Account
	}
	if tx.Customers.Sender != nil {
		rec.SenderID = tx.Customers.Sender.ID
	}
	for attempt := 0; ; attempt++ {
		rec.StellarMemo = p.newMemo()
		err = p.store.Create(ctx, rec)
		if !errors.Is(err, ErrExists) || attempt >= 3 {
			break
		}
		if existing, gerr := p.store.Get(ctx, tx.ID); gerr == nil {
			rec = existing
			err = nil
			break
		}
	}
	if err != nil {
		return err
	}
	p.audit.Record(ctx, audit.Entry{Action: "sep31.started", TransactionID: tx.ID, CustomerID: recv.ID,
		Detail: map[string]string{"amount_in": rec.AmountIn, "asset": rec.Asset, "amount_out": rec.AmountOut, "quote_id": rec.QuoteID}})
	return p.request(ctx, tx, rec)
}

// price returns the firm quote the transaction is paid at: the partner's own
// SEP-38 quote, which must match SAP's amounts, or a new one for amount_in.
func (p *Processor) price(ctx context.Context, tx *sap.Transaction) (*quote.Quote, string, error) {
	if tx.AmountIn == nil || tx.AmountIn.Asset == "" {
		return nil, "the transaction has no amount_in", nil
	}
	if tx.QuoteID != "" {
		q, err := p.quotes.Use(ctx, tx.QuoteID, tx.ID)
		if errors.Is(err, quote.ErrNotFound) {
			return nil, "quote " + tx.QuoteID + " is not known to the Business Server", nil
		}
		var uerr *quote.UserError
		if errors.As(err, &uerr) {
			return nil, uerr.Msg, nil
		}
		if err != nil {
			return nil, "", err
		}
		if q.SellAsset != tx.AmountIn.Asset || !money.Equal(q.SellAmount, tx.AmountIn.Amount) {
			return nil, "amount_in does not match the quote", nil
		}
		if tx.AmountOut != nil && tx.AmountOut.Amount != "" && !money.Equal(q.BuyAmount, tx.AmountOut.Amount) {
			return nil, "amount_out does not match the quote", nil
		}
		return q, "", nil
	}
	q, err := p.quotes.Price(ctx, quote.Request{Type: quote.TypeFirm, SellAsset: tx.AmountIn.Asset, BuyAsset: assetNGN,
		SellAmount: tx.AmountIn.Amount, ClientID: creator(tx)})
	var uerr *quote.UserError
	if errors.As(err, &uerr) {
		return nil, uerr.Msg, nil
	}
	if errors.Is(err, quote.ErrNoRate) {
		return nil, "", err
	}
	if err != nil {
		return nil, "", err
	}
	if _, err := p.quotes.Use(ctx, q.ID, tx.ID); err != nil {
		return nil, "", err
	}
	return q, "", nil
}

func (p *Processor) request(ctx context.Context, tx *sap.Transaction, rec *Receive) error {
	if rec.Requested {
		return nil
	}
	_, err := p.platform.RequestOnchainFunds(ctx, sap.RequestOnchainFunds{
		TransactionID:      tx.ID,
		Message:            "waiting for the sender's payment",
		AmountIn:           &sap.Amount{Amount: rec.AmountIn, Asset: rec.Asset},
		AmountOut:          &sap.Amount{Amount: rec.AmountOut, Asset: assetNGN},
		FeeDetails:         &sap.FeeDetails{Total: rec.FeeTotal, Asset: rec.FeeAsset},
		AmountExpected:     &sap.Amount{Amount: rec.AmountIn},
		DestinationAccount: p.distribution,
		Memo:               rec.StellarMemo,
		MemoType:           "id",
	})
	if err != nil {
		return err
	}
	rec.Requested = true
	return p.save(ctx, rec)
}

func (p *Processor) payOut(ctx context.Context, tx *sap.Transaction, rec *Receive) error {
	res, err := p.funds().Check(ctx, tx, fundsExpected(rec))
	if err != nil {
		return err
	}
	problem := res.Problem
	if problem == "" {
		if problem, err = p.checkQuote(ctx, rec, res.ClosedAt, true); err != nil {
			return err
		}
	}
	if problem != "" {
		return p.hold(ctx, tx.ID, rec, problem)
	}

	out, err := p.core.Pay(ctx, payout.Request{
		TransactionID: tx.ID, Amount: rec.AmountOut, BankCode: rec.BankCode, AccountNumber: rec.AccountNumber,
		Narration: "Slimepay transfer " + shortID(tx.ID), Network: p.network,
	})
	var rejected *payout.RejectedError
	if errors.As(err, &rejected) {
		return p.fail(ctx, tx.ID, rec, "payout rejected: "+rejected.Message)
	}
	if err != nil {
		// Core is idempotent on the transaction ID, so the next tick asks again
		// and gets the same answer.
		return err
	}
	if !money.Equal(out.Amount, rec.AmountOut) {
		return p.hold(ctx, tx.ID, rec, fmt.Sprintf("payout amount %s does not match expected %s", out.Amount, rec.AmountOut))
	}
	rec.PayoutRef, rec.PayoutStatus = out.Reference, out.Status
	if err := p.save(ctx, rec); err != nil {
		return err
	}
	return p.follow(ctx, tx.ID, rec, out)
}

func (p *Processor) checkPayout(ctx context.Context, tx *sap.Transaction) error {
	rec, err := p.store.Get(ctx, tx.ID)
	if err != nil {
		return err
	}
	out, err := p.core.Get(ctx, tx.ID)
	if errors.Is(err, payout.ErrNotFound) {
		return p.hold(ctx, tx.ID, rec, "core has no payout for a transaction marked pending_external")
	}
	if err != nil {
		return err
	}
	rec.PayoutRef, rec.PayoutStatus = out.Reference, out.Status
	if err := p.save(ctx, rec); err != nil {
		return err
	}
	if out.Status == payout.StatusProcessing && out.Error == "" {
		return nil
	}
	return p.follow(ctx, tx.ID, rec, out)
}

// follow moves the transaction on from the payout's status.
func (p *Processor) follow(ctx context.Context, txID string, rec *Receive, out *payout.Payout) error {
	if out.Status == payout.StatusProcessing && out.Error != "" {
		return p.hold(ctx, txID, rec, out.Error)
	}
	switch out.Status {
	case payout.StatusFailed:
		return p.fail(ctx, txID, rec, "payout failed: "+out.Error)
	case payout.StatusProcessing:
		return p.platform.NotifyOffchainFundsPending(ctx, txID, out.Reference, "naira payout in progress")
	case payout.StatusCompleted:
		tx, err := p.platform.GetTransaction(ctx, txID)
		if err != nil {
			return err
		}
		if tx.Status != sap.StatusPendingExternal {
			if err := p.platform.NotifyOffchainFundsPending(ctx, txID, out.Reference, "naira payout in progress"); err != nil {
				return err
			}
		}
		if err := p.platform.NotifyOffchainFundsSent(ctx, txID, out.Reference, "naira sent to the receiver's bank account"); err != nil {
			return err
		}
		p.audit.Record(ctx, audit.Entry{Action: "sep31.completed", TransactionID: txID, CustomerID: rec.ReceiverID,
			Detail: map[string]string{"payout_ref": out.Reference, "amount_out": rec.AmountOut}})
		return nil
	}
	return fmt.Errorf("unknown payout status %q", out.Status)
}

// checkQuote confirms the record still carries its quote's amounts and, at
// payout time only, that the payment closed before the quote expired.
func (p *Processor) checkQuote(ctx context.Context, rec *Receive, closedAt time.Time, atPayout bool) (string, error) {
	if rec.QuoteID == "" {
		return "", nil
	}
	q, err := p.quotes.Get(ctx, rec.QuoteID)
	if errors.Is(err, quote.ErrNotFound) {
		return "quote " + rec.QuoteID + " not found", nil
	}
	if err != nil {
		return "", err
	}
	switch {
	case q.SellAsset != rec.Asset || !money.Equal(q.SellAmount, rec.AmountIn):
		return "amount_in does not match the quote", nil
	case !money.Equal(q.BuyAmount, rec.AmountOut):
		return "naira amount does not match the quote", nil
	case q.TransactionID != "" && q.TransactionID != rec.TransactionID:
		return "quote " + q.ID + " belongs to another transaction", nil
	}
	if !atPayout {
		return "", nil
	}
	if closedAt.IsZero() {
		return "the payment's ledger close time is unknown, so the quote expiry cannot be checked", nil
	}
	if !closedAt.Before(q.ExpiresAt) {
		return fmt.Sprintf("payment closed at %s, after quote %s expired at %s", closedAt.Format(time.RFC3339), q.ID, q.ExpiresAt.Format(time.RFC3339)), nil
	}
	return "", nil
}

func (p *Processor) fail(ctx context.Context, txID string, rec *Receive, reason string) error {
	if rec != nil {
		rec.PayoutStatus = payout.StatusFailed
		if err := p.save(ctx, rec); err != nil {
			return err
		}
	}
	p.alerts.Alert(ctx, "sep31 failed", txID+": "+reason)
	p.audit.Record(ctx, audit.Entry{Action: "sep31.failed", TransactionID: txID, Detail: map[string]string{"reason": reason}})
	return p.platform.NotifyTransactionError(ctx, txID, reason)
}

func (p *Processor) hold(ctx context.Context, txID string, rec *Receive, reason string) error {
	if rec != nil {
		rec.Reconcile, rec.ReconcileNote = ReconcileMismatch, reason
		if err := p.save(ctx, rec); err != nil {
			return err
		}
	}
	p.alerts.Alert(ctx, "sep31 on hold", txID+": "+reason)
	p.audit.Record(ctx, audit.Entry{Action: "sep31.on_hold", TransactionID: txID, Detail: map[string]string{"reason": reason}})
	return p.platform.NotifyTransactionOnHold(ctx, txID, "under review")
}

func (p *Processor) save(ctx context.Context, rec *Receive) error {
	rec.UpdatedAt = p.now().UTC()
	return p.store.Update(ctx, rec)
}

func (p *Processor) funds() funds.Checker {
	return funds.Checker{Chain: p.chain, Distribution: p.distribution}
}

func creator(tx *sap.Transaction) string {
	if tx.Creator != nil {
		return tx.Creator.Account
	}
	return ""
}

// randomMemo is a random 63-bit id memo. The store's unique index catches the
// rare clash and start tries again.
func randomMemo() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return strconv.FormatUint(binary.BigEndian.Uint64(b[:])>>1, 10)
}

func shortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}
