package tracker

import (
	"context"
	"sort"
	"time"

	"aidmedium/stellar-anchor/internal/sap"

	"github.com/rs/zerolog/log"
)

// Latency is how long one completed transaction took: from the payment's
// ledger close to the payout going out, and from there to completed.
type Latency struct {
	TransactionID   string
	Sep             string
	PaymentClosedAt time.Time
	PayoutSentAt    time.Time
	CompletedAt     time.Time
}

func (l Latency) PaymentToPayout() time.Duration  { return l.PayoutSentAt.Sub(l.PaymentClosedAt) }
func (l Latency) PayoutToComplete() time.Duration { return l.CompletedAt.Sub(l.PayoutSentAt) }

func (t *Tracker) recordLatency(ctx context.Context, tx *sap.Transaction, st *State) {
	full := tx
	if len(full.StellarTransactions) == 0 {
		var err error
		if full, err = t.platform.GetTransaction(ctx, tx.ID); err != nil {
			log.Warn().Err(err).Str("tx", tx.ID).Msg("tracker: no transaction for latency")
			return
		}
	}
	var closed time.Time
	for _, s := range full.StellarTransactions {
		onLedger, err := t.chain.Transaction(ctx, s.ID)
		if err != nil {
			log.Warn().Err(err).Str("tx", tx.ID).Msg("tracker: no ledger close time for latency")
			return
		}
		if onLedger.ClosedAt.After(closed) {
			closed = onLedger.ClosedAt
		}
	}
	if closed.IsZero() || st.PayoutSentAt.IsZero() {
		return
	}
	l := Latency{TransactionID: tx.ID, Sep: st.Sep, PaymentClosedAt: closed, PayoutSentAt: st.PayoutSentAt, CompletedAt: st.Since}
	if err := t.store.SaveLatency(ctx, l); err != nil {
		log.Error().Err(err).Str("tx", tx.ID).Msg("tracker: failed to save latency")
	}
}

// Summary is the median and 95th percentile of each latency leg.
type Summary struct {
	Count                int           `json:"count"`
	PaymentToPayoutP50   time.Duration `json:"payment_to_payout_p50"`
	PaymentToPayoutP95   time.Duration `json:"payment_to_payout_p95"`
	PayoutToCompleteP50  time.Duration `json:"payout_to_complete_p50"`
	PayoutToCompleteP95  time.Duration `json:"payout_to_complete_p95"`
	PaymentToCompleteP50 time.Duration `json:"payment_to_complete_p50"`
	PaymentToCompleteP95 time.Duration `json:"payment_to_complete_p95"`
}

// Summarise reads the latencies of transactions completed since t.
func (t *Tracker) Summarise(ctx context.Context, since time.Time) (Summary, error) {
	ls, err := t.store.Latencies(ctx, since)
	if err != nil {
		return Summary{}, err
	}
	var a, b, c []time.Duration
	for _, l := range ls {
		a = append(a, l.PaymentToPayout())
		b = append(b, l.PayoutToComplete())
		c = append(c, l.CompletedAt.Sub(l.PaymentClosedAt))
	}
	return Summary{
		Count:                len(ls),
		PaymentToPayoutP50:   percentile(a, 50),
		PaymentToPayoutP95:   percentile(a, 95),
		PayoutToCompleteP50:  percentile(b, 50),
		PayoutToCompleteP95:  percentile(b, 95),
		PaymentToCompleteP50: percentile(c, 50),
		PaymentToCompleteP95: percentile(c, 95),
	}, nil
}

// percentile uses the nearest-rank method.
func percentile(ds []time.Duration, p int) time.Duration {
	if len(ds) == 0 {
		return 0
	}
	sorted := append([]time.Duration(nil), ds...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	rank := (p*len(sorted) + 99) / 100
	if rank < 1 {
		rank = 1
	}
	return sorted[rank-1]
}
