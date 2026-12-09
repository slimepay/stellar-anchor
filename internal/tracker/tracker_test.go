package tracker

import (
	"context"
	"fmt"
	"testing"
	"time"

	"aidmedium/stellar-anchor/internal/chain"
	"aidmedium/stellar-anchor/internal/sap"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var ctx = context.Background()

type platform struct{ txs map[string]*sap.Transaction }

func (p *platform) GetTransaction(_ context.Context, id string) (*sap.Transaction, error) {
	tx, ok := p.txs[id]
	if !ok {
		return nil, fmt.Errorf("not found")
	}
	cp := *tx
	return &cp, nil
}

func (p *platform) ListTransactions(_ context.Context, sep string, statuses []string, page, _ int) ([]sap.Transaction, error) {
	if page > 0 {
		return nil, nil
	}
	var out []sap.Transaction
	for _, tx := range p.txs {
		for _, s := range statuses {
			if tx.Sep == sep && tx.Status == s {
				out = append(out, *tx)
			}
		}
	}
	return out, nil
}

type ledger struct{ closed time.Time }

func (l ledger) Transaction(_ context.Context, hash string) (*chain.Transaction, error) {
	return &chain.Transaction{Hash: hash, Successful: true, ClosedAt: l.closed}, nil
}

func (ledger) IncomingPayments(context.Context, string, string, int) ([]chain.Payment, string, error) {
	return nil, "", nil
}

type alerts struct{ got []string }

func (a *alerts) Alert(_ context.Context, subject, detail string) {
	a.got = append(a.got, subject+": "+detail)
}

type listener struct{ got []Change }

func (l *listener) StatusChanged(_ context.Context, c Change) { l.got = append(l.got, c) }

type fixture struct {
	p     *platform
	store *MemStore
	al    *alerts
	ls    *listener
	tr    *Tracker
	now   time.Time
}

func setup(paymentClosed time.Time) *fixture {
	f := &fixture{p: &platform{txs: map[string]*sap.Transaction{}}, store: NewMemStore(), al: &alerts{}, ls: &listener{},
		now: time.Date(2027, 1, 5, 10, 0, 0, 0, time.UTC)}
	f.tr = New(f.p, f.store, ledger{closed: paymentClosed}, f.al, []string{"24", "6", "31"}, 30*time.Minute)
	f.tr.now = func() time.Time { return f.now }
	f.tr.Listen(f.ls)
	return f
}

func (f *fixture) set(id, sep, status string) {
	f.p.txs[id] = &sap.Transaction{ID: id, Sep: sep, Kind: "withdrawal", Status: status,
		StellarTransactions: []sap.StellarTransaction{{ID: "hash-" + id}}}
}

func TestRecordsEveryChangeOnce(t *testing.T) {
	f := setup(time.Time{})
	f.set("tx-1", "24", "incomplete")
	f.tr.Tick(ctx)
	f.tr.Tick(ctx)

	f.p.txs["tx-1"].Status = "pending_user_transfer_start"
	f.now = f.now.Add(time.Minute)
	f.tr.Tick(ctx)

	hist, err := f.tr.History(ctx, "tx-1")
	require.NoError(t, err)
	require.Len(t, hist, 2)
	assert.Equal(t, "", hist[0].From)
	assert.Equal(t, "incomplete", hist[0].To)
	assert.Equal(t, "incomplete", hist[1].From)
	assert.Equal(t, "pending_user_transfer_start", hist[1].To)
	assert.Len(t, f.ls.got, 2, "listeners hear each change once")
}

func TestFollowsTransactionsIntoAFinalStatus(t *testing.T) {
	f := setup(time.Time{})
	f.set("tx-1", "31", "pending_receiver")
	f.tr.Tick(ctx)

	f.p.txs["tx-1"].Status = "completed"
	f.p.txs["tx-1"].ExternalTransactionID = "anchor-tx-1"
	f.tr.Tick(ctx)

	st, err := f.store.State(ctx, "tx-1")
	require.NoError(t, err)
	assert.Equal(t, "completed", st.Status)
	assert.Equal(t, "anchor-tx-1", st.PayoutRef)
	open, _ := f.store.OpenStates(ctx)
	assert.Empty(t, open)
}

func TestBusinessServerChangesAreRecordedAsMade(t *testing.T) {
	f := setup(time.Time{})
	f.set("tx-1", "24", "pending_anchor")
	f.tr.Tick(ctx)

	f.tr.Observe(ctx, "tx-1", sap.StatusPendingExternal, "anchor-tx-1")
	hist, _ := f.tr.History(ctx, "tx-1")
	require.Len(t, hist, 2)
	assert.Equal(t, SourceBusinessServer, hist[1].Source)
	assert.Equal(t, "anchor-tx-1", hist[1].PayoutRef)
}

func TestStuckAlertsOnceAndSkipsUserWaits(t *testing.T) {
	f := setup(time.Time{})
	f.set("stuck", "24", "pending_anchor")
	f.set("abandoned", "24", "incomplete")
	f.set("unpaid", "31", "pending_sender")
	f.tr.Tick(ctx)

	f.now = f.now.Add(29 * time.Minute)
	f.tr.Tick(ctx)
	assert.Empty(t, f.al.got, "not stuck before 30 minutes")

	f.now = f.now.Add(2 * time.Minute)
	f.tr.Tick(ctx)
	f.tr.Tick(ctx)
	require.Len(t, f.al.got, 1, "one alert, for the one stuck transaction")
	assert.Contains(t, f.al.got[0], "stuck")

	f.p.txs["stuck"].Status = "on_hold"
	f.tr.Tick(ctx)
	f.now = f.now.Add(31 * time.Minute)
	f.tr.Tick(ctx)
	assert.Len(t, f.al.got, 2, "a new status starts a new clock")
}

func TestLatency(t *testing.T) {
	paid := time.Date(2027, 1, 5, 9, 59, 0, 0, time.UTC)
	f := setup(paid)
	f.set("tx-1", "24", "pending_anchor")
	f.tr.Tick(ctx)

	f.now = f.now.Add(20 * time.Second)
	f.tr.Observe(ctx, "tx-1", sap.StatusPendingExternal, "ref")
	f.now = f.now.Add(40 * time.Second)
	f.p.txs["tx-1"].Status = "completed"
	f.tr.Tick(ctx)

	l, ok := f.store.Lat["tx-1"]
	require.True(t, ok)
	assert.Equal(t, 80*time.Second, l.PaymentToPayout())
	assert.Equal(t, 40*time.Second, l.PayoutToComplete())

	sum, err := f.tr.Summarise(ctx, paid.Add(-time.Hour))
	require.NoError(t, err)
	assert.Equal(t, 1, sum.Count)
	assert.Equal(t, 80*time.Second, sum.PaymentToPayoutP50)
	assert.Equal(t, 120*time.Second, sum.PaymentToCompleteP95)
}

func TestPercentile(t *testing.T) {
	var ds []time.Duration
	for i := 1; i <= 20; i++ {
		ds = append(ds, time.Duration(i)*time.Second)
	}
	assert.Equal(t, 10*time.Second, percentile(ds, 50))
	assert.Equal(t, 19*time.Second, percentile(ds, 95))
	assert.Equal(t, time.Duration(0), percentile(nil, 95))
}
