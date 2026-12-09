package sep31

import (
	"context"
	"errors"
	"math/big"
	"testing"
	"time"

	"aidmedium/stellar-anchor/internal/audit"
	"aidmedium/stellar-anchor/internal/chain"
	"aidmedium/stellar-anchor/internal/customer"
	"aidmedium/stellar-anchor/internal/payout"
	"aidmedium/stellar-anchor/internal/quote"
	"aidmedium/stellar-anchor/internal/sap"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	usdc         = "stellar:USDC:GBBD47IF6LWK7P7MDEVSCWR7DPUWV3NY3DTQEVFL4NAT4AQH3ZLLFLA5"
	distribution = "GDIST"
	partner      = "GPARTNER"
)

var ctx = context.Background()

type platform struct {
	txs     map[string]*sap.Transaction
	calls   []string
	request *sap.RequestOnchainFunds
}

func (p *platform) GetTransaction(_ context.Context, id string) (*sap.Transaction, error) {
	tx, ok := p.txs[id]
	if !ok {
		return nil, errors.New("not found")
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

func (p *platform) RequestOnchainFunds(_ context.Context, r sap.RequestOnchainFunds) (*sap.Transaction, error) {
	p.calls = append(p.calls, "request:"+r.TransactionID)
	p.request = &r
	tx := p.txs[r.TransactionID]
	tx.Status, tx.Memo, tx.MemoType = sap.StatusPendingSender, r.Memo, r.MemoType
	return tx, nil
}

func (p *platform) set(id, status string) { p.txs[id].Status = status }

func (p *platform) NotifyOffchainFundsPending(_ context.Context, id, ref, _ string) error {
	p.calls = append(p.calls, "pending:"+id)
	p.set(id, sap.StatusPendingExternal)
	p.txs[id].ExternalTransactionID = ref
	return nil
}

func (p *platform) NotifyOffchainFundsSent(_ context.Context, id, ref, _ string) error {
	p.calls = append(p.calls, "sent:"+id)
	p.set(id, sap.StatusCompleted)
	p.txs[id].ExternalTransactionID = ref
	return nil
}

func (p *platform) NotifyTransactionError(_ context.Context, id, _ string) error {
	p.calls = append(p.calls, "error:"+id)
	p.set(id, sap.StatusError)
	return nil
}

func (p *platform) NotifyTransactionOnHold(_ context.Context, id, _ string) error {
	p.calls = append(p.calls, "on_hold:"+id)
	p.set(id, sap.StatusOnHold)
	return nil
}

type customers map[string]*customer.Customer

func (c customers) GetTyped(_ context.Context, id string) (*customer.Customer, error) {
	if cu, ok := c[id]; ok {
		return cu, nil
	}
	return nil, customer.ErrNotFound
}

type core struct {
	payouts   map[string]*payout.Payout
	transfers int
	status    string
	rejectPay string
	lastNet   string
}

func (c *core) Banks(context.Context) ([]payout.Bank, error) { return nil, nil }
func (c *core) ResolveAccount(context.Context, string, string) (string, error) {
	return "BOLA ADE", nil
}

func (c *core) Pay(_ context.Context, req payout.Request) (*payout.Payout, error) {
	c.lastNet = req.Network
	if c.rejectPay != "" {
		return nil, &payout.RejectedError{Message: c.rejectPay}
	}
	if p, ok := c.payouts[req.TransactionID]; ok {
		cp := *p
		return &cp, nil
	}
	c.transfers++
	p := &payout.Payout{TransactionID: req.TransactionID, Status: c.status, Reference: "anchor-" + req.TransactionID, Amount: req.Amount}
	c.payouts[req.TransactionID] = p
	cp := *p
	return &cp, nil
}

func (c *core) Get(_ context.Context, id string) (*payout.Payout, error) {
	p, ok := c.payouts[id]
	if !ok {
		return nil, payout.ErrNotFound
	}
	cp := *p
	return &cp, nil
}

type ledger struct{ txs map[string]*chain.Transaction }

func (l *ledger) Transaction(_ context.Context, hash string) (*chain.Transaction, error) {
	if tx, ok := l.txs[hash]; ok {
		return tx, nil
	}
	return nil, chain.ErrNotFound
}

func (l *ledger) IncomingPayments(context.Context, string, string, int) ([]chain.Payment, string, error) {
	return nil, "", nil
}

type alerts struct{ got []string }

func (a *alerts) Alert(_ context.Context, subject, detail string) {
	a.got = append(a.got, subject+": "+detail)
}

type rateFeed struct{}

func (rateFeed) UsdtNgnRate(context.Context) (*payout.Rate, error) {
	return &payout.Rate{Rate: "1600", Source: quote.SourceCoinGeckoUSDT, FetchedAt: time.Now().UTC()}, nil
}

type env struct {
	p      *platform
	cu     customers
	core   *core
	ledger *ledger
	al     *alerts
	store  *MemStore
	quotes *quote.Service
	qstore *quote.MemStore
	proc   *Processor
}

func newEnv() *env {
	qs := quote.NewMemStore()
	rates := &quote.Rates{Core: rateFeed{}, USDCAsset: usdc, ConfiguredUSDC: big.NewRat(1500, 1), ConfiguredXLM: big.NewRat(250, 1), MaxAge: 15 * time.Minute}
	e := &env{
		p: &platform{txs: map[string]*sap.Transaction{}},
		cu: customers{
			"recv-1":   {ID: "recv-1", Type: customer.TypeSep31Receiver, Status: customer.StatusAccepted, Fields: map[string]string{"bank_number": "000013", "bank_account_number": "0123456789"}},
			"sender-1": {ID: "sender-1", Type: customer.TypeSep31Sender, Status: customer.StatusAccepted, Fields: map[string]string{}},
		},
		core:   &core{payouts: map[string]*payout.Payout{}, status: payout.StatusCompleted},
		ledger: &ledger{txs: map[string]*chain.Transaction{}},
		al:     &alerts{},
		store:  NewMemStore(),
		qstore: qs,
		quotes: quote.NewService(rates, quote.Fee{}, qs, 5*time.Minute),
	}
	e.proc = NewProcessor(e.p, e.store, e.cu, e.quotes, e.core, e.ledger, e.al, audit.Nop{}, distribution, "testnet")
	memo := 1000
	e.proc.newMemo = func() string { memo++; return big.NewInt(int64(memo)).String() }
	return e
}

func (e *env) receive(id, receiver, amount, quoteID string) {
	e.p.txs[id] = &sap.Transaction{ID: id, Sep: "31", Kind: sap.KindReceive, Status: sap.StatusPendingReceiver,
		AmountIn: &sap.Amount{Amount: amount, Asset: usdc}, QuoteID: quoteID, Creator: &sap.StellarID{Account: partner},
		Customers: &sap.Customers{Sender: &sap.CustomerRef{ID: "sender-1"}, Receiver: &sap.CustomerRef{ID: receiver}}}
}

// pay records the partner's payment as SAP's observer would.
func (e *env) pay(id, amount string, closed time.Time) {
	tx := e.p.txs[id]
	rec := e.store.M[id]
	hash := "hash-" + id
	tx.Status = sap.StatusPendingReceiver
	tx.AmountIn = &sap.Amount{Amount: rec.AmountIn, Asset: rec.Asset}
	tx.AmountOut = &sap.Amount{Amount: rec.AmountOut, Asset: "iso4217:NGN"}
	tx.StellarTransactions = []sap.StellarTransaction{{ID: hash, Memo: rec.StellarMemo}}
	e.ledger.txs[hash] = &chain.Transaction{Hash: hash, Successful: true, Memo: rec.StellarMemo, ClosedAt: closed,
		Payments: []chain.Payment{{TxHash: hash, From: partner, To: distribution, Asset: rec.Asset, Amount: amount}}}
}

func TestHappyPath(t *testing.T) {
	e := newEnv()
	e.receive("tx-1", "recv-1", "100", "")

	e.proc.Tick(ctx)
	rec, err := e.store.Get(ctx, "tx-1")
	require.NoError(t, err, "the record exists before the partner is told where to pay")
	require.NotNil(t, e.p.request)
	assert.Equal(t, distribution, e.p.request.DestinationAccount)
	assert.Equal(t, rec.StellarMemo, e.p.request.Memo)
	assert.Equal(t, "id", e.p.request.MemoType)
	assert.Equal(t, "160000.00", rec.AmountOut)
	assert.NotEmpty(t, rec.QuoteID, "a firm quote is made when the partner brought none")
	assert.Equal(t, sap.StatusPendingSender, e.p.txs["tx-1"].Status)

	e.proc.Tick(ctx)
	assert.Empty(t, e.core.payouts, "nothing is paid before the partner pays")

	e.pay("tx-1", "100", time.Now())
	e.proc.Tick(ctx)
	assert.Equal(t, sap.StatusCompleted, e.p.txs["tx-1"].Status)
	assert.Equal(t, "160000.00", e.core.payouts["tx-1"].Amount)
	assert.Equal(t, "testnet", e.core.lastNet)
	assert.Equal(t, "anchor-tx-1", e.p.txs["tx-1"].ExternalTransactionID)
	assert.Empty(t, e.al.got)

	e.proc.ReconcileCompleted(ctx)
	assert.Equal(t, ReconcileOK, e.store.M["tx-1"].Reconcile)
}

func TestPartnerQuoteIsUsedAndLocked(t *testing.T) {
	e := newEnv()
	q, err := e.quotes.Price(ctx, quote.Request{Type: quote.TypeFirm, SellAsset: usdc, BuyAsset: "iso4217:NGN", SellAmount: "50", ClientID: partner})
	require.NoError(t, err)
	e.receive("tx-1", "recv-1", "50", q.ID)
	e.p.txs["tx-1"].AmountOut = &sap.Amount{Amount: q.BuyAmount, Asset: "iso4217:NGN"}

	e.proc.Tick(ctx)
	assert.Equal(t, q.ID, e.store.M["tx-1"].QuoteID)
	assert.Equal(t, "tx-1", e.qstore.M[q.ID].TransactionID)

	e.pay("tx-1", "50", q.ExpiresAt.Add(time.Second))
	e.proc.Tick(ctx)
	assert.Equal(t, sap.StatusOnHold, e.p.txs["tx-1"].Status, "a payment after the quote expired is held")
	assert.Empty(t, e.core.payouts)
}

func TestQuoteMismatchFails(t *testing.T) {
	e := newEnv()
	q, err := e.quotes.Price(ctx, quote.Request{Type: quote.TypeFirm, SellAsset: usdc, BuyAsset: "iso4217:NGN", SellAmount: "50", ClientID: partner})
	require.NoError(t, err)
	e.receive("tx-1", "recv-1", "60", q.ID)

	e.proc.Tick(ctx)
	assert.Equal(t, sap.StatusError, e.p.txs["tx-1"].Status)
	assert.Nil(t, e.p.request)
}

func TestReceiverKYC(t *testing.T) {
	t.Run("in review waits", func(t *testing.T) {
		e := newEnv()
		e.cu["recv-1"].Status = customer.StatusProcessing
		e.receive("tx-1", "recv-1", "100", "")
		e.proc.Tick(ctx)
		assert.Nil(t, e.p.request, "no payment is requested before the receiver is accepted")
		assert.Equal(t, sap.StatusPendingReceiver, e.p.txs["tx-1"].Status)
		assert.Empty(t, e.store.M)
	})
	t.Run("rejected fails", func(t *testing.T) {
		e := newEnv()
		e.cu["recv-1"].Status = customer.StatusRejected
		e.receive("tx-1", "recv-1", "100", "")
		e.proc.Tick(ctx)
		assert.Equal(t, sap.StatusError, e.p.txs["tx-1"].Status)
		assert.Empty(t, e.core.payouts)
	})
	t.Run("unknown receiver fails", func(t *testing.T) {
		e := newEnv()
		e.receive("tx-1", "nobody", "100", "")
		e.proc.Tick(ctx)
		assert.Equal(t, sap.StatusError, e.p.txs["tx-1"].Status)
	})
	t.Run("a sender cannot be the receiver", func(t *testing.T) {
		e := newEnv()
		e.receive("tx-1", "sender-1", "100", "")
		e.proc.Tick(ctx)
		assert.Equal(t, sap.StatusError, e.p.txs["tx-1"].Status)
	})
}

func TestWrongPaymentsAreHeld(t *testing.T) {
	cases := map[string]func(e *env){
		"short amount": func(e *env) { e.pay("tx-1", "99", time.Now()) },
		"wrong memo": func(e *env) {
			e.pay("tx-1", "100", time.Now())
			e.ledger.txs["hash-tx-1"].Memo = "999"
		},
		"not on the ledger": func(e *env) {
			e.pay("tx-1", "100", time.Now())
			delete(e.ledger.txs, "hash-tx-1")
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			e := newEnv()
			e.receive("tx-1", "recv-1", "100", "")
			e.proc.Tick(ctx)
			mutate(e)
			e.proc.Tick(ctx)
			assert.Equal(t, sap.StatusOnHold, e.p.txs["tx-1"].Status)
			assert.Empty(t, e.core.payouts)
			assert.Len(t, e.al.got, 1)
		})
	}
}

func TestDuplicatePayoutRefused(t *testing.T) {
	e := newEnv()
	e.core.status = payout.StatusProcessing
	e.receive("tx-1", "recv-1", "100", "")
	e.proc.Tick(ctx)
	e.pay("tx-1", "100", time.Now())
	e.proc.Tick(ctx)
	e.p.txs["tx-1"].Status = sap.StatusPendingReceiver
	e.proc.Tick(ctx)
	e.proc.Tick(ctx)
	assert.Equal(t, 1, e.core.transfers, "one payout per SAP transaction")
}

func TestNetworkMismatchRefused(t *testing.T) {
	e := newEnv()
	e.core.rejectPay = "network mismatch: core anchor payouts run on mainnet"
	e.receive("tx-1", "recv-1", "100", "")
	e.proc.Tick(ctx)
	e.pay("tx-1", "100", time.Now())
	e.proc.Tick(ctx)
	assert.Equal(t, sap.StatusError, e.p.txs["tx-1"].Status)
	assert.Empty(t, e.core.payouts)
}

func TestKnowsMemo(t *testing.T) {
	e := newEnv()
	e.receive("tx-1", "recv-1", "100", "")
	e.proc.Tick(ctx)
	known, err := e.proc.KnowsMemo(ctx, e.store.M["tx-1"].StellarMemo)
	require.NoError(t, err)
	assert.True(t, known)

	e.receive("tx-2", "recv-1", "100", "")
	e.p.txs["tx-2"].Status, e.p.txs["tx-2"].Memo = sap.StatusPendingSender, "424242"
	known, err = e.proc.KnowsMemo(ctx, "424242")
	require.NoError(t, err)
	assert.True(t, known, "an open SAP transaction the loop has not recorded is found by scanning")

	known, err = e.proc.KnowsMemo(ctx, "777")
	require.NoError(t, err)
	assert.False(t, known)
}

func TestReconcileFlagsMismatch(t *testing.T) {
	e := newEnv()
	e.receive("tx-1", "recv-1", "100", "")
	e.proc.Tick(ctx)
	e.pay("tx-1", "100", time.Now())
	e.proc.Tick(ctx)
	e.core.payouts["tx-1"].Amount = "1.00"

	e.proc.ReconcileCompleted(ctx)
	assert.Equal(t, ReconcileMismatch, e.store.M["tx-1"].Reconcile)
	require.Len(t, e.al.got, 1)
	e.proc.ReconcileCompleted(ctx)
	assert.Len(t, e.al.got, 1, "reported once")
}

func TestOnlyReceivesAreProcessed(t *testing.T) {
	e := newEnv()
	e.receive("tx-1", "recv-1", "100", "")
	e.p.txs["tx-1"].Kind = sap.KindWithdrawal
	e.proc.Tick(ctx)
	assert.Nil(t, e.p.request)
}
