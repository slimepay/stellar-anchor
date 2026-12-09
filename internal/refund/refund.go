// Package refund holds unmatched incoming payments for review. A payment is
// refunded only after one admin marks it and a second approves it, and only if
// its memo is still unknown at approval. Core signs and submits the refund
// (decision D8) and reports the hash back, which is checked on the ledger.
package refund

import (
	"context"
	"errors"
	"fmt"
	"time"

	"aidmedium/stellar-anchor/internal/alert"
	"aidmedium/stellar-anchor/internal/audit"
	"aidmedium/stellar-anchor/internal/chain"
	"aidmedium/stellar-anchor/internal/money"
)

type Status string

const (
	StatusOpen     Status = "open"
	StatusMarked   Status = "marked"
	StatusApproved Status = "approved"
	StatusRefunded Status = "refunded"
	StatusMatched  Status = "matched"
)

type Payment struct {
	TxHash       string    `json:"tx_hash"`
	From         string    `json:"from"`
	Asset        string    `json:"asset"`
	Amount       string    `json:"amount"`
	Memo         string    `json:"memo,omitempty"`
	Reason       string    `json:"reason"`
	Status       Status    `json:"status"`
	SeenAt       time.Time `json:"seen_at"`
	MarkedBy     string    `json:"marked_by,omitempty"`
	MarkedAt     time.Time `json:"marked_at,omitzero"`
	ApprovedBy   string    `json:"approved_by,omitempty"`
	ApprovedAt   time.Time `json:"approved_at,omitzero"`
	RefundTxHash string    `json:"refund_tx_hash,omitempty"`
	RefundedAt   time.Time `json:"refunded_at,omitzero"`
}

// Instruction is what core has to send to refund an approved payment.
type Instruction struct {
	TxHash string `json:"tx_hash"`
	From   string `json:"from"`
	To     string `json:"to"`
	Asset  string `json:"asset"`
	Amount string `json:"amount"`
	Memo   string `json:"memo"`
}

type Store interface {
	// Insert adds a payment and returns ErrExists if it is already held.
	Insert(ctx context.Context, p *Payment) error
	Get(ctx context.Context, txHash string) (*Payment, error)
	List(ctx context.Context, statuses []Status, limit int) ([]Payment, error)
	// Transition saves p only if the stored payment is still in status from,
	// and reports whether it did.
	Transition(ctx context.Context, p *Payment, from Status) (bool, error)
}

// Memos reports whether any transaction now has a memo.
type Memos interface {
	KnowsMemo(ctx context.Context, memo string) (bool, error)
}

var (
	ErrNotFound   = errors.New("payment is not held for review")
	ErrExists     = errors.New("payment is already held")
	ErrState      = errors.New("payment is not in the right state for this")
	ErrSameAdmin  = errors.New("the admin who marked a refund cannot approve it")
	ErrNowMatched = errors.New("the payment's memo now matches a transaction, so it will not be refunded")
	ErrBadRefund  = errors.New("refund transaction does not match the approved refund")
	ErrNoAdmin    = errors.New("admin id is required")
)

type Service struct {
	store        Store
	memos        Memos
	chain        chain.Reader
	distribution string
	alerts       alert.Alerter
	audit        audit.Logger
	now          func() time.Time
}

func NewService(store Store, memos Memos, ch chain.Reader, distribution string, alerts alert.Alerter, log audit.Logger) *Service {
	return &Service{store: store, memos: memos, chain: ch, distribution: distribution,
		alerts: alerts, audit: log, now: time.Now}
}

// Unmatched holds a payment the reconciler could not match. It is safe to call
// again for the same payment.
func (s *Service) Unmatched(ctx context.Context, p chain.Payment, reason string) error {
	err := s.store.Insert(ctx, &Payment{TxHash: p.TxHash, From: p.From, Asset: p.Asset, Amount: p.Amount,
		Memo: p.Memo, Reason: reason, Status: StatusOpen, SeenAt: s.now().UTC()})
	if errors.Is(err, ErrExists) {
		return nil
	}
	return err
}

// Handled reports a payment that was refunded or turned out to be matched, so
// the reconciler stops reporting it.
func (s *Service) Handled(ctx context.Context, txHash string) (bool, error) {
	p, err := s.store.Get(ctx, txHash)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return p.Status == StatusRefunded || p.Status == StatusMatched, nil
}

func (s *Service) List(ctx context.Context, statuses []Status) ([]Payment, error) {
	return s.store.List(ctx, statuses, 200)
}

func (s *Service) Mark(ctx context.Context, txHash, admin string) (*Payment, error) {
	if admin == "" {
		return nil, ErrNoAdmin
	}
	p, err := s.store.Get(ctx, txHash)
	if err != nil {
		return nil, err
	}
	if p.Status != StatusOpen {
		return nil, ErrState
	}
	p.Status, p.MarkedBy, p.MarkedAt = StatusMarked, admin, s.now().UTC()
	if err := s.transition(ctx, p, StatusOpen); err != nil {
		return nil, err
	}
	s.record(ctx, "refund.marked", p, admin)
	return p, nil
}

// Approve checks the memo again and, if it is still unknown, returns what core
// must send. A payment is approved once, so the instruction is given once.
func (s *Service) Approve(ctx context.Context, txHash, admin string) (*Instruction, error) {
	if admin == "" {
		return nil, ErrNoAdmin
	}
	p, err := s.store.Get(ctx, txHash)
	if err != nil {
		return nil, err
	}
	if p.Status != StatusMarked {
		return nil, ErrState
	}
	if admin == p.MarkedBy {
		return nil, ErrSameAdmin
	}
	if p.Memo != "" {
		known, err := s.memos.KnowsMemo(ctx, p.Memo)
		if err != nil {
			return nil, fmt.Errorf("memo check: %w", err)
		}
		if known {
			p.Status = StatusMatched
			if err := s.transition(ctx, p, StatusMarked); err != nil {
				return nil, err
			}
			s.record(ctx, "refund.cancelled_matched", p, admin)
			s.alerts.Alert(ctx, "refund cancelled", fmt.Sprintf("payment %s now matches memo %s", p.TxHash, p.Memo))
			return nil, ErrNowMatched
		}
	}
	p.Status, p.ApprovedBy, p.ApprovedAt = StatusApproved, admin, s.now().UTC()
	if err := s.transition(ctx, p, StatusMarked); err != nil {
		return nil, err
	}
	s.record(ctx, "refund.approved", p, admin)
	return s.instruction(p), nil
}

// Sent records the refund core submitted, after checking on the ledger that it
// pays the approved amount back to the payer with the refund memo.
func (s *Service) Sent(ctx context.Context, txHash, refundTxHash, admin string) (*Payment, error) {
	if admin == "" {
		return nil, ErrNoAdmin
	}
	p, err := s.store.Get(ctx, txHash)
	if err != nil {
		return nil, err
	}
	if p.Status == StatusRefunded && p.RefundTxHash == refundTxHash {
		return p, nil
	}
	if p.Status != StatusApproved {
		return nil, ErrState
	}
	tx, err := s.chain.Transaction(ctx, refundTxHash)
	if err != nil {
		return nil, err
	}
	if !s.paysBack(tx, s.instruction(p)) {
		return nil, ErrBadRefund
	}
	p.Status, p.RefundTxHash, p.RefundedAt = StatusRefunded, refundTxHash, s.now().UTC()
	if err := s.transition(ctx, p, StatusApproved); err != nil {
		return nil, err
	}
	s.record(ctx, "refund.sent", p, admin)
	return p, nil
}

// Instruction returns what core must send for a payment that is approved and
// not yet refunded.
func (s *Service) Instruction(ctx context.Context, txHash string) (*Instruction, error) {
	p, err := s.store.Get(ctx, txHash)
	if err != nil {
		return nil, err
	}
	if p.Status != StatusApproved {
		return nil, ErrState
	}
	return s.instruction(p), nil
}

func (s *Service) instruction(p *Payment) *Instruction {
	return &Instruction{TxHash: p.TxHash, From: s.distribution, To: p.From, Asset: p.Asset,
		Amount: p.Amount, Memo: Memo(p.TxHash)}
}

// Memo is the text memo a refund carries, which ties it to one payment.
func Memo(txHash string) string {
	if len(txHash) > 20 {
		txHash = txHash[:20]
	}
	return "refund:" + txHash
}

func (s *Service) paysBack(tx *chain.Transaction, in *Instruction) bool {
	if !tx.Successful || tx.Memo != in.Memo {
		return false
	}
	for _, op := range tx.Payments {
		if op.From == in.From && op.To == in.To && op.Asset == in.Asset && money.Equal(op.Amount, in.Amount) {
			return true
		}
	}
	return false
}

func (s *Service) transition(ctx context.Context, p *Payment, from Status) error {
	ok, err := s.store.Transition(ctx, p, from)
	if err != nil {
		return err
	}
	if !ok {
		return ErrState
	}
	return nil
}

func (s *Service) record(ctx context.Context, action string, p *Payment, admin string) {
	d := map[string]string{"tx_hash": p.TxHash, "amount": p.Amount, "asset": p.Asset, "admin": admin}
	if p.RefundTxHash != "" {
		d["refund_tx_hash"] = p.RefundTxHash
	}
	s.audit.Record(ctx, audit.Entry{Action: action, Detail: d})
}
