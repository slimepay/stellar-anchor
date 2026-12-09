// Package tracker records the SAP status history of every transaction. It
// polls SAP for open transactions and also records the changes the Business
// Server makes itself, as it makes them. Webhooks, stuck-transaction alerts
// and latency all read from it.
package tracker

import (
	"context"
	"errors"
	"time"

	"aidmedium/stellar-anchor/internal/alert"
	"aidmedium/stellar-anchor/internal/chain"
	"aidmedium/stellar-anchor/internal/sap"

	"github.com/rs/zerolog/log"
)

const pageSize = 100

// Open lists the statuses a transaction can still move on from.
var Open = []string{
	"incomplete", "pending_user_transfer_start", "pending_user_transfer_complete", "pending_external",
	"pending_anchor", "on_hold", "pending_stellar", "pending_trust", "pending_user",
	"pending_customer_info_update", "pending_transaction_info_update", "pending_sender", "pending_receiver",
}

// waitingOnUser are open statuses that wait for the user or the sender.
// Users abandon them, so they never count as stuck.
var waitingOnUser = map[string]bool{
	"incomplete": true, "pending_user_transfer_start": true, "pending_sender": true,
}

// Final reports whether no further status change is expected.
func Final(status string) bool {
	for _, s := range Open {
		if s == status {
			return false
		}
	}
	return status != ""
}

// Change is one status change of one transaction.
type Change struct {
	TransactionID string
	Sep           string
	From          string
	To            string
	At            time.Time
	PayoutRef     string
	Source        string
	// Tx is the transaction as SAP last reported it, when known.
	Tx *sap.Transaction
}

const (
	SourcePoll           = "poll"
	SourceBusinessServer = "business_server"
)

// State is the latest known status of a transaction.
type State struct {
	TransactionID string
	Sep           string
	Status        string
	Since         time.Time
	PayoutRef     string
	StuckAlerted  bool
	// PayoutSentAt is when the payout first went out: the move to
	// pending_external, or straight to completed.
	PayoutSentAt time.Time
	UpdatedAt    time.Time
}

type Store interface {
	State(ctx context.Context, txID string) (*State, error)
	SaveState(ctx context.Context, s *State) error
	// OpenStates lists every tracked transaction not in a final status.
	OpenStates(ctx context.Context) ([]State, error)
	AppendChange(ctx context.Context, c Change) error
	History(ctx context.Context, txID string) ([]Change, error)
	SaveLatency(ctx context.Context, l Latency) error
	Latencies(ctx context.Context, since time.Time) ([]Latency, error)
}

var ErrNotFound = errors.New("transaction not tracked")

// Listener hears about every status change, for webhooks.
type Listener interface {
	StatusChanged(ctx context.Context, c Change)
}

type Platform interface {
	GetTransaction(ctx context.Context, id string) (*sap.Transaction, error)
	ListTransactions(ctx context.Context, sep string, statuses []string, page, pageSize int) ([]sap.Transaction, error)
}

type Tracker struct {
	platform   Platform
	store      Store
	chain      chain.Reader
	alerts     alert.Alerter
	listeners  []Listener
	seps       []string
	stuckAfter time.Duration
	now        func() time.Time
}

func New(platform Platform, store Store, reader chain.Reader, alerts alert.Alerter, seps []string, stuckAfter time.Duration) *Tracker {
	return &Tracker{platform: platform, store: store, chain: reader, alerts: alerts, seps: seps, stuckAfter: stuckAfter, now: time.Now}
}

func (t *Tracker) Listen(l Listener) { t.listeners = append(t.listeners, l) }

func (t *Tracker) Run(ctx context.Context, every time.Duration) {
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		t.Tick(ctx)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// Tick records the status of every open transaction, follows tracked ones
// that have left the open list, and alerts on stuck ones.
func (t *Tracker) Tick(ctx context.Context) {
	seen := map[string]bool{}
	for _, sep := range t.seps {
		for page := 0; page < 20; page++ {
			txs, err := t.platform.ListTransactions(ctx, sep, Open, page, pageSize)
			if err != nil {
				log.Error().Err(err).Str("sep", sep).Msg("tracker: failed to list transactions")
				break
			}
			for i := range txs {
				seen[txs[i].ID] = true
				t.record(ctx, &txs[i], SourcePoll)
			}
			if len(txs) < pageSize {
				break
			}
		}
	}

	open, err := t.store.OpenStates(ctx)
	if err != nil {
		log.Error().Err(err).Msg("tracker: failed to load open transactions")
		return
	}
	for _, st := range open {
		if !seen[st.TransactionID] {
			tx, err := t.platform.GetTransaction(ctx, st.TransactionID)
			if err != nil {
				log.Error().Err(err).Str("tx", st.TransactionID).Msg("tracker: failed to load transaction")
				continue
			}
			t.record(ctx, tx, SourcePoll)
		}
	}
	t.checkStuck(ctx)
}

// Observe records a status the Business Server has just set.
func (t *Tracker) Observe(ctx context.Context, txID, status, payoutRef string) {
	t.record(ctx, &sap.Transaction{ID: txID, Status: status, ExternalTransactionID: payoutRef}, SourceBusinessServer)
}

func (t *Tracker) record(ctx context.Context, tx *sap.Transaction, source string) {
	now := t.now().UTC()
	st, err := t.store.State(ctx, tx.ID)
	switch {
	case errors.Is(err, ErrNotFound):
		st = &State{TransactionID: tx.ID}
	case err != nil:
		log.Error().Err(err).Str("tx", tx.ID).Msg("tracker: failed to load state")
		return
	}
	if tx.Sep != "" {
		st.Sep = tx.Sep
	}
	if tx.ExternalTransactionID != "" {
		st.PayoutRef = tx.ExternalTransactionID
	}
	if st.Status == tx.Status {
		if st.UpdatedAt.IsZero() {
			st.UpdatedAt = now
			_ = t.store.SaveState(ctx, st)
		}
		return
	}

	c := Change{TransactionID: tx.ID, Sep: st.Sep, From: st.Status, To: tx.Status, At: now, PayoutRef: st.PayoutRef, Source: source}
	if tx.Kind != "" {
		c.Tx = tx
	}
	if err := t.store.AppendChange(ctx, c); err != nil {
		log.Error().Err(err).Str("tx", tx.ID).Msg("tracker: failed to record change")
		return
	}
	if st.PayoutSentAt.IsZero() && (tx.Status == sap.StatusPendingExternal || tx.Status == sap.StatusCompleted) {
		st.PayoutSentAt = now
	}
	st.Status, st.Since, st.StuckAlerted, st.UpdatedAt = tx.Status, now, false, now
	if err := t.store.SaveState(ctx, st); err != nil {
		log.Error().Err(err).Str("tx", tx.ID).Msg("tracker: failed to save state")
	}
	if tx.Status == sap.StatusCompleted {
		t.recordLatency(ctx, tx, st)
	}
	for _, l := range t.listeners {
		l.StatusChanged(ctx, c)
	}
}

func (t *Tracker) checkStuck(ctx context.Context) {
	open, err := t.store.OpenStates(ctx)
	if err != nil {
		return
	}
	now := t.now().UTC()
	for i := range open {
		st := &open[i]
		if st.StuckAlerted || waitingOnUser[st.Status] || now.Sub(st.Since) <= t.stuckAfter {
			continue
		}
		t.alerts.Alert(ctx, "transaction stuck", st.TransactionID+" (SEP-"+st.Sep+") has been "+st.Status+" since "+st.Since.Format(time.RFC3339))
		st.StuckAlerted = true
		if err := t.store.SaveState(ctx, st); err != nil {
			log.Error().Err(err).Str("tx", st.TransactionID).Msg("tracker: failed to save stuck mark")
		}
	}
}

// History returns every recorded status change of the transaction, oldest first.
func (t *Tracker) History(ctx context.Context, txID string) ([]Change, error) {
	return t.store.History(ctx, txID)
}
