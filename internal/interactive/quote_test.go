package interactive

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"aidmedium/stellar-anchor/internal/audit"
	"aidmedium/stellar-anchor/internal/checkout"
	"aidmedium/stellar-anchor/internal/customer"
	"aidmedium/stellar-anchor/internal/payout"
	"aidmedium/stellar-anchor/internal/quote"
	"aidmedium/stellar-anchor/internal/sap"
	"aidmedium/stellar-anchor/internal/withdrawal"

	"github.com/stellar/go-stellar-sdk/strkey"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type liveRate struct{}

func (liveRate) UsdtNgnRate(context.Context) (*payout.Rate, error) {
	return &payout.Rate{Rate: "1600", Source: quote.SourceCoinGeckoUSDT, FetchedAt: time.Now().UTC()}, nil
}

// starter records the quoted withdrawals the page starts.
type starter struct {
	started []withdrawal.Options
	amount  string
	err     error
}

func (s *starter) StartWith(_ context.Context, tx *sap.Transaction, _, _ string, amount string, opts withdrawal.Options) (*withdrawal.Withdrawal, error) {
	if s.err != nil {
		return nil, s.err
	}
	s.started = append(s.started, opts)
	s.amount = amount
	w := &withdrawal.Withdrawal{TransactionID: tx.ID, Asset: asset, AmountIn: opts.Quote.SellAmount, AmountOut: opts.Quote.BuyAmount, AccountName: "ADA OBI"}
	return w, nil
}

type quoteFixture struct {
	*fixture
	quotes *quote.Service
	store  *quote.MemStore
	start  *starter
}

func setupQuotes(t *testing.T) *quoteFixture {
	t.Helper()
	f := setup(t)
	store := quote.NewMemStore()
	rates := &quote.Rates{Core: liveRate{}, USDCAsset: asset, ConfiguredUSDC: big.NewRat(1500, 1), ConfiguredXLM: big.NewRat(250, 1), MaxAge: 15 * time.Minute}
	svc := quote.NewService(rates, quote.Fee{Percent: big.NewRat(2, 100)}, store, 5*time.Minute)
	st := &starter{}
	f.h.EnableQuotes(svc, st)
	timeNow = time.Now
	t.Cleanup(func() { timeNow = time.Now })
	return &quoteFixture{fixture: f, quotes: svc, store: store, start: st}
}

func (f *quoteFixture) onlyQuote(t *testing.T) quote.Quote {
	t.Helper()
	require.Len(t, f.store.M, 1)
	for _, q := range f.store.M {
		return q
	}
	return quote.Quote{}
}

func (f *quoteFixture) accept(id string) *httptest.ResponseRecorder {
	return f.post(url.Values{"transaction_id": {"tx-1"}, "token": {f.tok}, "step": {"accept"}, "quote_id": {id}})
}

func TestRejectedCustomerSeesUnsuccessful(t *testing.T) {
	f := setupQuotes(t)
	f.c.saved["GUSER:"] = &customer.Customer{ID: "cust-1", Status: customer.StatusRejected, Fields: map[string]string{"first_name": "Ada"}}

	body := f.get(f.tok).Body.String()
	assert.Contains(t, body, "Verification Unsuccessful")
	assert.Contains(t, body, "Try Again")
	assert.NotContains(t, body, `name="amount"`)
}

func TestCustomerInReviewSeesNoForm(t *testing.T) {
	f := setupQuotes(t)
	f.c.saved["GUSER:"] = &customer.Customer{ID: "cust-1", Status: customer.StatusProcessing, KYCPending: true, Fields: map[string]string{}}

	body := f.get(f.tok).Body.String()
	assert.Contains(t, body, "Under review")
	assert.NotContains(t, body, `name="amount"`)
	assert.NotContains(t, body, "Verify Your Identity")
}

// With SEP-38 off the KYC status view is off too, and the first screen is the
// Tranche 1 page: no "Under review" screen and no rejection message.
func TestStatusViewOffKeepsTranche1Page(t *testing.T) {
	f := setup(t)
	f.c.saved["GUSER:"] = &customer.Customer{ID: "cust-1", Status: customer.StatusProcessing, KYCPending: true, Fields: map[string]string{}}
	assert.NotContains(t, f.get(f.tok).Body.String(), "Under review")

	f.c.saved["GUSER:"] = &customer.Customer{ID: "cust-1", Status: customer.StatusRejected, Fields: map[string]string{"first_name": "Ada"}}
	assert.NotContains(t, f.get(f.tok).Body.String(), "We could not verify your identity")
}

func TestQuoteShownBeforeAnyStart(t *testing.T) {
	f := setupQuotes(t)
	f.verified()

	resp := f.post(f.withdrawForm())
	require.Equal(t, http.StatusOK, resp.Code)
	body := resp.Body.String()
	assert.Contains(t, body, "Review Your Quote")
	assert.Contains(t, body, "Accept")

	q := f.onlyQuote(t)
	assert.Contains(t, body, q.ID)
	assert.Equal(t, "10.0000000", q.SellAmount)
	assert.Equal(t, "0.2000000", q.FeeTotal)
	assert.Equal(t, "15680.00", q.BuyAmount)
	assert.Equal(t, "GUSER", q.ClientID)
	assert.Empty(t, f.start.started, "no request_onchain_funds before Accept")
	assert.Equal(t, 0, f.w.started)
}

func TestAcceptStartsWithTheQuote(t *testing.T) {
	f := setupQuotes(t)
	f.verified()
	f.post(f.withdrawForm())
	q := f.onlyQuote(t)

	resp := f.accept(q.ID)
	require.Equal(t, http.StatusOK, resp.Code)
	assert.Contains(t, resp.Body.String(), "Almost done")
	require.Len(t, f.start.started, 1)
	assert.Equal(t, q.ID, f.start.started[0].Quote.ID)
	assert.Nil(t, f.start.started[0].Payee)
	assert.Equal(t, "tx-1", f.store.M[q.ID].TransactionID, "the quote is bound to the transaction")
}

func TestExpiredQuoteIsReplaced(t *testing.T) {
	f := setupQuotes(t)
	f.verified()
	f.post(f.withdrawForm())
	old := f.onlyQuote(t)
	timeNow = func() time.Time { return old.ExpiresAt.Add(time.Second) }

	resp := f.accept(old.ID)
	body := resp.Body.String()
	assert.Contains(t, body, "The quote expired")
	assert.Empty(t, f.start.started, "an expired quote never starts the withdrawal")
	require.Len(t, f.store.M, 2, "a new quote is offered")
	for id := range f.store.M {
		if id != old.ID {
			assert.Contains(t, body, id)
		}
	}
}

func TestQuoteOfAnotherAccountRefused(t *testing.T) {
	f := setupQuotes(t)
	f.verified()
	other, err := f.quotes.Price(context.Background(), quote.Request{Type: quote.TypeFirm, SellAsset: asset, BuyAsset: quote.AssetNGN, SellAmount: "10", ClientID: "GOTHER"})
	require.NoError(t, err)

	resp := f.accept(other.ID)
	assert.Equal(t, http.StatusBadRequest, resp.Code)
	assert.Empty(t, f.start.started)

	resp = f.accept("no-such-quote")
	assert.Equal(t, http.StatusBadRequest, resp.Code)
}

func TestWalletQuoteFixesTheAmount(t *testing.T) {
	f := setupQuotes(t)
	f.verified()
	wq, err := f.quotes.Price(context.Background(), quote.Request{Type: quote.TypeFirm, SellAsset: asset, BuyAsset: quote.AssetNGN, SellAmount: "40", ClientID: "GUSER"})
	require.NoError(t, err)
	f.p.tx.QuoteID = wq.ID

	form := f.get(f.tok).Body.String()
	assert.Contains(t, form, `value="40.0000000"`)
	assert.Contains(t, form, "readonly")

	resp := f.post(f.withdrawForm())
	assert.Contains(t, resp.Body.String(), wq.ID, "the wallet's quote is offered, not a new one")
	assert.Len(t, f.store.M, 1)

	f.accept(wq.ID)
	require.Len(t, f.start.started, 1)
	assert.Equal(t, wq.ID, f.start.started[0].Quote.ID)
}

func TestExpiredWalletQuoteSendsUserBack(t *testing.T) {
	f := setupQuotes(t)
	f.verified()
	wq, err := f.quotes.Price(context.Background(), quote.Request{Type: quote.TypeFirm, SellAsset: asset, BuyAsset: quote.AssetNGN, SellAmount: "40", ClientID: "GUSER"})
	require.NoError(t, err)
	f.p.tx.QuoteID = wq.ID
	timeNow = func() time.Time { return wq.ExpiresAt.Add(time.Second) }

	resp := f.accept(wq.ID)
	assert.Contains(t, resp.Body.String(), "Go back to your wallet")
	assert.Empty(t, f.start.started)
	assert.Len(t, f.store.M, 1, "the page does not replace a wallet's quote")
}

func TestQuotesOffKeepsTranche1Flow(t *testing.T) {
	f := setup(t)
	f.verified()
	resp := f.post(f.withdrawForm())
	assert.Contains(t, resp.Body.String(), "Almost done")
	assert.Equal(t, 1, f.w.started)
}

// checkout

type checkoutFixture struct {
	*quoteFixture
	priv   ed25519.PrivateKey
	orders *checkout.MemStore
}

func setupCheckout(t *testing.T, payeeStatus string) *checkoutFixture {
	t.Helper()
	f := setupQuotes(t)
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	addr, err := strkey.Encode(strkey.VersionByteAccountID, pub)
	require.NoError(t, err)
	v, err := checkout.NewVerifier(addr, "testnet")
	require.NoError(t, err)
	orders := checkout.NewMemStore()
	f.c.saved[checkout.PayeeAccount("m-1")+":"] = &customer.Customer{ID: "payee-1", Status: payeeStatus,
		Fields: map[string]string{"bank_number": "000014", "bank_account_number": "9876543210"}}
	svc := checkout.NewService(v, orders, f.c, checkout.Limits{PerCheckout: big.NewRat(500000, 1)}, asset, audit.Nop{})
	f.h.EnableCheckout(svc, true)
	return &checkoutFixture{quoteFixture: f, priv: priv, orders: orders}
}

func (f *checkoutFixture) order(t *testing.T, id, amount string, exp time.Time) string {
	t.Helper()
	tok, err := checkout.Sign(f.priv, checkout.Claims{Version: 1, MerchantID: "m-1", MerchantName: "Mama Put Foods", OrderID: id,
		AmountNGN: amount, Asset: "USDC", Network: "testnet", Expires: exp.Unix()})
	require.NoError(t, err)
	return tok
}

func TestCheckoutShowsOrderAndPaysThePayee(t *testing.T) {
	f := setupCheckout(t, customer.StatusAccepted)
	tok := f.order(t, "o-1", "16000", time.Now().Add(10*time.Minute))

	body := f.get(f.tok, "&order="+url.QueryEscape(tok)).Body.String()
	assert.Contains(t, body, "Pay Mama Put Foods")
	assert.Contains(t, body, "Merchant Receives")
	q := f.onlyQuote(t)
	assert.Equal(t, "order:o-1", q.Reference)
	assert.Equal(t, "10.0000000", q.SellAmount, "the shopper sends the order's value")
	assert.Equal(t, "15680.00", q.BuyAmount, "the 2% fee comes out of the merchant's payout")
	assert.Equal(t, "GUSER", f.orders.M["o-1"].Shopper, "the shopper's address is recorded")

	resp := f.accept(q.ID)
	assert.Contains(t, resp.Body.String(), "Almost done")
	require.Len(t, f.start.started, 1)
	p := f.start.started[0].Payee
	require.NotNil(t, p)
	assert.Equal(t, "9876543210", p.AccountNumber, "the merchant's verified account, not the shopper's")
	assert.Equal(t, "o-1", p.OrderID)
}

func TestCheckoutIgnoresPostedBankAndAmount(t *testing.T) {
	f := setupCheckout(t, customer.StatusAccepted)
	f.get(f.tok, "&order="+url.QueryEscape(f.order(t, "o-1", "16000", time.Now().Add(10*time.Minute))))
	q := f.onlyQuote(t)

	form := url.Values{"transaction_id": {"tx-1"}, "token": {f.tok}, "step": {"accept"}, "quote_id": {q.ID},
		"amount": {"1"}, "bank_number": {"000013"}, "bank_account_number": {"0000000001"}}
	f.post(form)
	require.Len(t, f.start.started, 1)
	assert.Equal(t, "9876543210", f.start.started[0].Payee.AccountNumber)
	assert.Equal(t, "10.0000000", f.start.amount)
}

func TestCheckoutRefusals(t *testing.T) {
	t.Run("forged token", func(t *testing.T) {
		f := setupCheckout(t, customer.StatusAccepted)
		tok := f.order(t, "o-1", "16000", time.Now().Add(10*time.Minute))
		body := f.get(f.tok, "&order="+url.QueryEscape(tok[:len(tok)-4]+"AAAA")).Body.String()
		assert.Contains(t, body, "not valid")
		assert.Empty(t, f.orders.M)
	})
	t.Run("altered amount", func(t *testing.T) {
		f := setupCheckout(t, customer.StatusAccepted)
		other := f.order(t, "o-1", "1", time.Now().Add(10*time.Minute))
		real := f.order(t, "o-1", "16000", time.Now().Add(10*time.Minute))
		forged := other[:indexDot(other)] + real[indexDot(real):]
		body := f.get(f.tok, "&order="+url.QueryEscape(forged)).Body.String()
		assert.Contains(t, body, "not valid")
	})
	t.Run("expired token", func(t *testing.T) {
		f := setupCheckout(t, customer.StatusAccepted)
		body := f.get(f.tok, "&order="+url.QueryEscape(f.order(t, "o-1", "16000", time.Now().Add(-time.Minute)))).Body.String()
		assert.Contains(t, body, "expired")
	})
	t.Run("payee not verified", func(t *testing.T) {
		f := setupCheckout(t, customer.StatusProcessing)
		body := f.get(f.tok, "&order="+url.QueryEscape(f.order(t, "o-1", "16000", time.Now().Add(10*time.Minute)))).Body.String()
		assert.Contains(t, body, "cannot take Stellar payments yet")
		assert.Empty(t, f.orders.M)
	})
	t.Run("over the limit", func(t *testing.T) {
		f := setupCheckout(t, customer.StatusAccepted)
		body := f.get(f.tok, "&order="+url.QueryEscape(f.order(t, "o-1", "600000", time.Now().Add(10*time.Minute)))).Body.String()
		assert.Contains(t, body, "limit")
	})
	t.Run("order already paid by another transaction", func(t *testing.T) {
		f := setupCheckout(t, customer.StatusAccepted)
		f.orders.M["o-1"] = checkout.Order{OrderID: "o-1", MerchantID: "m-1", TransactionID: "tx-other", AmountNGN: "16000.00", BoundAt: time.Now()}
		body := f.get(f.tok, "&order="+url.QueryEscape(f.order(t, "o-1", "16000", time.Now().Add(10*time.Minute)))).Body.String()
		assert.Contains(t, body, "already being paid")
	})
	t.Run("plain quote cannot pay an order", func(t *testing.T) {
		f := setupCheckout(t, customer.StatusAccepted)
		f.get(f.tok, "&order="+url.QueryEscape(f.order(t, "o-1", "16000", time.Now().Add(10*time.Minute))))
		plain, err := f.quotes.Price(context.Background(), quote.Request{Type: quote.TypeFirm, SellAsset: asset, BuyAsset: quote.AssetNGN, SellAmount: "1", ClientID: "GUSER"})
		require.NoError(t, err)
		resp := f.accept(plain.ID)
		assert.Equal(t, http.StatusBadRequest, resp.Code)
		assert.Empty(t, f.start.started)
	})
}

func indexDot(s string) int {
	for i := range s {
		if s[i] == '.' {
			return i
		}
	}
	return -1
}
