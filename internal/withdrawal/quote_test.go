package withdrawal

import (
	"testing"
	"time"

	"aidmedium/stellar-anchor/internal/quote"
	"aidmedium/stellar-anchor/internal/sap"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var quoteExpiry = time.Date(2026, 12, 21, 9, 5, 0, 0, time.UTC)

func withQuotes(e *env) *quote.MemStore {
	store := quote.NewMemStore()
	e.svc.SetQuotes(store)
	return store
}

func firmQuote(store *quote.MemStore, id, asset, sell, buy, fee string) *quote.Quote {
	q := &quote.Quote{ID: id, Type: quote.TypeFirm, SellAsset: asset, SellAmount: sell, BuyAsset: AssetNGN, BuyAmount: buy,
		FeeTotal: fee, FeeAsset: asset, Rate: "1600.0000000", RateSource: quote.SourceCoinGeckoUSDT, ExpiresAt: quoteExpiry}
	store.M[id] = *q
	return q
}

// paidAt funds a quoted withdrawal with a payment that closed at t.
func (e *env) paidAt(id, amount string, t time.Time) {
	e.funded(id, amount, "777")
	e.chain.txs["hash-"+id].ClosedAt = t
}

func TestStartWithoutOptionsSendsTheTranche1Request(t *testing.T) {
	e := newEnv(incomplete("tx-1", "24", assetUSDC))
	tx, _ := e.platform.GetTransaction(ctx, "tx-1")
	_, err := e.svc.StartWith(ctx, tx, user, "", "10", Options{})
	require.NoError(t, err)

	assert.Equal(t, sap.RequestOnchainFunds{
		TransactionID:  "tx-1",
		Message:        "waiting for your payment",
		AmountIn:       &sap.Amount{Amount: "10.0000000", Asset: assetUSDC},
		AmountOut:      &sap.Amount{Amount: "15000.00", Asset: AssetNGN},
		FeeDetails:     &sap.FeeDetails{Total: "0", Asset: assetUSDC},
		AmountExpected: &sap.Amount{Amount: "10.0000000"},
	}, *e.platform.request)
	assert.Empty(t, e.store.m["tx-1"].QuoteID)
}

func TestStartWithQuoteUsesItsAmountsAndFee(t *testing.T) {
	e := newEnv(incomplete("tx-1", "24", assetUSDC))
	q := firmQuote(withQuotes(e), "q-1", assetUSDC, "100.0000000", "156320.00", "2.3000000")
	tx, _ := e.platform.GetTransaction(ctx, "tx-1")

	w, err := e.svc.StartWith(ctx, tx, user, "", "ignored", Options{Quote: q})
	require.NoError(t, err)

	assert.Equal(t, "q-1", w.QuoteID)
	r := e.platform.request
	assert.Equal(t, "100.0000000", r.AmountIn.Amount)
	assert.Equal(t, "156320.00", r.AmountOut.Amount)
	assert.Equal(t, &sap.FeeDetails{Total: "2.3000000", Asset: assetUSDC}, r.FeeDetails)
	assert.Equal(t, "100.0000000", r.AmountExpected.Amount)
}

func TestStartRefusesQuoteForAnotherAsset(t *testing.T) {
	e := newEnv(incomplete("tx-1", "24", assetUSDC))
	q := firmQuote(withQuotes(e), "q-1", AssetXLM, "100.0000000", "25000.00", "0")
	tx, _ := e.platform.GetTransaction(ctx, "tx-1")

	_, err := e.svc.StartWith(ctx, tx, user, "", "", Options{Quote: q})
	var uerr *UserError
	assert.ErrorAs(t, err, &uerr)
	assert.Nil(t, e.platform.request, "no request_onchain_funds for a refused quote")
}

func TestNewQuoteReplacesAnUnstartedOne(t *testing.T) {
	e := newEnv(incomplete("tx-1", "24", assetUSDC))
	store := withQuotes(e)
	old := firmQuote(store, "q-old", assetUSDC, "10.0000000", "16000.00", "0")
	e.platform.failOn = "request_onchain_funds"
	tx, _ := e.platform.GetTransaction(ctx, "tx-1")
	_, err := e.svc.StartWith(ctx, tx, user, "", "", Options{Quote: old})
	require.Error(t, err)

	e.platform.failOn = ""
	fresh := firmQuote(store, "q-new", assetUSDC, "10.0000000", "16100.00", "0")
	w, err := e.svc.StartWith(ctx, tx, user, "", "", Options{Quote: fresh})
	require.NoError(t, err)
	assert.Equal(t, "q-new", w.QuoteID)
	assert.Equal(t, "16100.00", e.platform.request.AmountOut.Amount)
}

func startQuoted(t *testing.T, e *env, store *quote.MemStore) {
	t.Helper()
	q := firmQuote(store, "q-1", assetUSDC, "10.0000000", "16000.00", "0")
	tx, _ := e.platform.GetTransaction(ctx, "tx-1")
	_, err := e.svc.StartWith(ctx, tx, user, "", "", Options{Quote: q})
	require.NoError(t, err)
}

func TestLockedRatePaysBeforeExpiry(t *testing.T) {
	e := newEnv(incomplete("tx-1", "24", assetUSDC))
	startQuoted(t, e, withQuotes(e))
	e.paidAt("tx-1", "10", quoteExpiry.Add(-time.Second))

	e.proc.Tick(ctx)
	assert.Equal(t, sap.StatusCompleted, e.platform.txs["tx-1"].Status)
	assert.Equal(t, "16000.00", e.core.payouts["tx-1"].Amount, "the quoted naira is paid")
}

func TestLockedRateHolds(t *testing.T) {
	cases := map[string]func(e *env, store *quote.MemStore){
		"paid at expiry":    func(e *env, _ *quote.MemStore) { e.paidAt("tx-1", "10", quoteExpiry) },
		"paid after expiry": func(e *env, _ *quote.MemStore) { e.paidAt("tx-1", "10", quoteExpiry.Add(time.Minute)) },
		"close time unknown": func(e *env, _ *quote.MemStore) {
			e.paidAt("tx-1", "10", time.Time{})
		},
		"naira differs from quote": func(e *env, store *quote.MemStore) {
			e.paidAt("tx-1", "10", quoteExpiry.Add(-time.Minute))
			q := store.M["q-1"]
			q.BuyAmount = "17000.00"
			store.M["q-1"] = q
		},
		"sell amount differs from quote": func(e *env, store *quote.MemStore) {
			e.paidAt("tx-1", "10", quoteExpiry.Add(-time.Minute))
			q := store.M["q-1"]
			q.SellAmount = "9.0000000"
			store.M["q-1"] = q
		},
		"quote bound to another transaction": func(e *env, store *quote.MemStore) {
			e.paidAt("tx-1", "10", quoteExpiry.Add(-time.Minute))
			q := store.M["q-1"]
			q.TransactionID = "tx-other"
			store.M["q-1"] = q
		},
		"quote missing": func(e *env, store *quote.MemStore) {
			e.paidAt("tx-1", "10", quoteExpiry.Add(-time.Minute))
			delete(store.M, "q-1")
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			e := newEnv(incomplete("tx-1", "24", assetUSDC))
			store := withQuotes(e)
			startQuoted(t, e, store)
			setup(e, store)

			e.proc.Tick(ctx)
			assert.Equal(t, sap.StatusOnHold, e.platform.txs["tx-1"].Status)
			assert.Empty(t, e.core.payouts, "nothing is paid at the old rate")
			require.Len(t, e.alerts.got, 1)
		})
	}
}

func TestReconcilerIgnoresExpiryButChecksQuoteAmounts(t *testing.T) {
	e := newEnv(incomplete("tx-1", "24", assetUSDC))
	store := withQuotes(e)
	startQuoted(t, e, store)
	e.paidAt("tx-1", "10", quoteExpiry.Add(-time.Second))
	e.proc.Tick(ctx)
	require.Equal(t, sap.StatusCompleted, e.platform.txs["tx-1"].Status)

	NewReconciler(e.proc, &memCursor{}).Tick(ctx)
	assert.Equal(t, ReconcileOK, e.store.m["tx-1"].Reconcile, "a completed quoted withdrawal reconciles after its quote expired")

	w := e.store.m["tx-1"]
	w.Reconcile = ReconcilePending
	e.store.m["tx-1"] = w
	q := store.M["q-1"]
	q.BuyAmount = "1.00"
	store.M["q-1"] = q
	NewReconciler(e.proc, &memCursor{}).Tick(ctx)
	assert.Equal(t, ReconcileMismatch, e.store.m["tx-1"].Reconcile)
}

func TestCheckoutPayeeReplacesTheSigningAccount(t *testing.T) {
	e := newEnv(incomplete("tx-1", "24", assetUSDC))
	e.platform.txs["tx-1"].Creator = &sap.StellarID{Account: "GSHOPPER"}
	q := firmQuote(withQuotes(e), "q-1", assetUSDC, "10.0000000", "16000.00", "0")
	tx, _ := e.platform.GetTransaction(ctx, "tx-1")

	w, err := e.svc.StartWith(ctx, tx, "GSHOPPER", "", "", Options{Quote: q, Payee: &Payee{
		CustomerID: "merchant-cust", BankCode: "000014", AccountNumber: "9876543210", MerchantID: "m-1", OrderID: "o-1",
	}})
	require.NoError(t, err, "the shopper needs no KYC of their own")
	assert.Equal(t, "merchant-cust", w.CustomerID)
	assert.Equal(t, "000014", w.BankCode)
	assert.Equal(t, "9876543210", w.AccountNumber)
	assert.Equal(t, "m-1", w.MerchantID)
	assert.Equal(t, "o-1", w.OrderID)
	assert.Equal(t, "GSHOPPER", w.Account)
}
