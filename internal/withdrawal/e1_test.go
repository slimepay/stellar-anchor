package withdrawal

import (
	"context"
	"errors"
	"sort"
	"testing"
	"time"

	"aidmedium/stellar-anchor/internal/chain"
	"aidmedium/stellar-anchor/internal/sap"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type memoSource struct {
	memos map[string]bool
	err   error
}

func (m memoSource) KnowsMemo(_ context.Context, memo string) (bool, error) {
	return m.memos[memo], m.err
}

type review struct {
	unmatched []string
	handled   map[string]bool
}

func (r *review) Unmatched(_ context.Context, p chain.Payment, _ string) error {
	r.unmatched = append(r.unmatched, p.TxHash)
	return nil
}

func (r *review) Handled(_ context.Context, txHash string) (bool, error) {
	return r.handled[txHash], nil
}

var e1Now = time.Date(2027, 1, 10, 12, 0, 0, 0, time.UTC)

func e1Reconciler(e *env, cursor *memCursor) *Reconciler {
	r := NewReconciler(e.proc, cursor)
	r.SetGrace(10 * time.Minute)
	r.now = func() time.Time { return e1Now }
	return r
}

func pay(hash, memo, cursor string, closed time.Time) chain.Payment {
	return chain.Payment{TxHash: hash, From: "GSENDER", To: distribution, Asset: assetUSDC, Amount: "10", Memo: memo, Cursor: cursor, ClosedAt: closed}
}

func TestMemoInEitherStoreIsMatched(t *testing.T) {
	e := newEnv(incomplete("tx-1", "24", assetUSDC))
	completed(t, e, "tx-1")
	e.chain.incoming = []chain.Payment{
		pay("withdrawal", "777", "c1", e1Now.Add(-time.Hour)),
		pay("sep31", "5001", "c2", e1Now.Add(-time.Hour)),
		pay("neither", "9999", "c3", e1Now.Add(-time.Hour)),
	}
	r := e1Reconciler(e, &memCursor{})
	r.AddMemoSource(memoSource{memos: map[string]bool{"5001": true}})
	rv := &review{}
	r.SetReview(rv)

	r.Tick(ctx)
	require.Len(t, e.alerts.got, 1)
	assert.Contains(t, e.alerts.got[0], "neither")
	assert.Equal(t, []string{"neither"}, rv.unmatched, "unmatched payments go to review")
}

func TestPaymentInsideGraceIsNotReported(t *testing.T) {
	e := newEnv(incomplete("tx-1", "24", assetUSDC))
	completed(t, e, "tx-1")
	e.chain.incoming = []chain.Payment{
		pay("old-stray", "1111", "c1", e1Now.Add(-time.Hour)),
		pay("fresh", "2222", "c2", e1Now.Add(-time.Minute)),
		pay("after", "3333", "c3", e1Now.Add(-time.Hour)),
	}
	cursor := &memCursor{}
	r := e1Reconciler(e, cursor)

	r.Tick(ctx)
	require.Len(t, e.alerts.got, 1, "only the payment before the fresh one is reported")
	assert.Contains(t, e.alerts.got[0], "old-stray")
	assert.Equal(t, "c1", cursor.v, "the cursor stops just before the fresh payment")
}

func TestPaymentPastGraceIsReported(t *testing.T) {
	e := newEnv(incomplete("tx-1", "24", assetUSDC))
	completed(t, e, "tx-1")
	e.chain.incoming = []chain.Payment{pay("late", "2222", "c1", e1Now.Add(-11*time.Minute))}

	e1Reconciler(e, &memCursor{}).Tick(ctx)
	require.Len(t, e.alerts.got, 1)
	assert.Contains(t, e.alerts.got[0], "late")
}

func TestMemoStoreErrorStopsWithoutAlerting(t *testing.T) {
	e := newEnv(incomplete("tx-1", "24", assetUSDC))
	completed(t, e, "tx-1")
	e.chain.incoming = []chain.Payment{pay("p", "2222", "c1", e1Now.Add(-time.Hour))}
	cursor := &memCursor{}
	r := e1Reconciler(e, cursor)
	r.AddMemoSource(memoSource{err: errors.New("sap down")})

	r.Tick(ctx)
	assert.Empty(t, e.alerts.got)
	assert.Empty(t, cursor.v, "the cursor does not move past an unchecked payment")
}

func TestRefundedPaymentIsNotReportedAgain(t *testing.T) {
	e := newEnv(incomplete("tx-1", "24", assetUSDC))
	completed(t, e, "tx-1")
	e.chain.incoming = []chain.Payment{pay("refunded", "2222", "c1", e1Now.Add(-time.Hour))}
	r := e1Reconciler(e, &memCursor{})
	r.SetReview(&review{handled: map[string]bool{"refunded": true}})

	r.Tick(ctx)
	assert.Empty(t, e.alerts.got)
}

// listing records the SEPs and statuses the processor asks SAP for.
type listing struct {
	*fakePlatform
	seps map[string]bool
}

func (l *listing) ListTransactions(c context.Context, sep string, statuses []string, page, size int) ([]sap.Transaction, error) {
	l.seps[sep] = true
	return l.fakePlatform.ListTransactions(c, sep, statuses, page, size)
}

func TestWithdrawalLoopNeverTakesSEP31(t *testing.T) {
	e := newEnv()
	l := &listing{fakePlatform: e.platform, seps: map[string]bool{}}
	e.svc.platform = l
	e.proc.Tick(ctx)
	var seps []string
	for s := range l.seps {
		seps = append(seps, s)
	}
	sort.Strings(seps)
	assert.Equal(t, []string{"24", "6"}, seps, "the withdrawal loop lists exactly SEP-24 and SEP-6")

	recv := &sap.Transaction{ID: "rx-1", Sep: "24", Kind: "receive", Status: sap.StatusPendingAnchor}
	e2 := newEnv(recv)
	e2.proc.Tick(ctx)
	assert.Empty(t, e2.platform.calls, "a receive handed to the withdrawal handlers is skipped")
	assert.Empty(t, e2.core.payouts)
}
