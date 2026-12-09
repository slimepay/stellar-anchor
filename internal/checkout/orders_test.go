package checkout

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"aidmedium/stellar-anchor/internal/sap"
	"aidmedium/stellar-anchor/internal/withdrawal"

	"github.com/go-chi/chi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeWithdrawals map[string]*withdrawal.Withdrawal

func (f fakeWithdrawals) Get(_ context.Context, id string) (*withdrawal.Withdrawal, error) {
	if w, ok := f[id]; ok {
		return w, nil
	}
	return nil, withdrawal.ErrNotFound
}

type fakeTransactions map[string]*sap.Transaction

func (f fakeTransactions) GetTransaction(_ context.Context, id string) (*sap.Transaction, error) {
	return f[id], nil
}

func ordersFixture(t *testing.T) http.Handler {
	t.Helper()
	store := NewMemStore()
	now := time.Date(2027, 1, 5, 10, 0, 0, 0, time.UTC)
	require.NoError(t, store.Bind(context.Background(), &Order{OrderID: "cs_paid", MerchantID: "m1", AmountNGN: "15000.00",
		Asset: "stellar:native", TransactionID: "tx-paid", Shopper: "GSHOP", BoundAt: now}))
	require.NoError(t, store.Bind(context.Background(), &Order{OrderID: "cs_open", MerchantID: "m1", AmountNGN: "5000.00",
		Asset: "stellar:native", TransactionID: "tx-open", Shopper: "GSHOP", BoundAt: now.Add(time.Minute)}))
	require.NoError(t, store.Bind(context.Background(), &Order{OrderID: "cs_other", MerchantID: "m2", AmountNGN: "1.00",
		Asset: "stellar:native", TransactionID: "tx-other", BoundAt: now}))
	done := now.Add(5 * time.Minute)
	h := NewOrdersHandler(store,
		fakeWithdrawals{"tx-paid": {TransactionID: "tx-paid", AmountIn: "25.0000000", AmountOut: "14700.00",
			FeeTotal: "0.5000000", FeeAsset: "stellar:native", QuoteID: "q1", Rate: "600", PayoutRef: "anchor-tx-paid", PayoutStatus: "completed"}},
		fakeTransactions{"tx-paid": {ID: "tx-paid", Status: "completed", CompletedAt: &done,
			StellarTransactions: []sap.StellarTransaction{{ID: "abc123"}}}})
	r := chi.NewRouter()
	h.Routes(r)
	return r
}

func TestOrdersListIsPerMerchantNewestFirst(t *testing.T) {
	rec := httptest.NewRecorder()
	ordersFixture(t).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/merchants/m1/orders", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	var body struct{ Orders []OrderView }
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Len(t, body.Orders, 2, "another merchant's orders are not listed")
	assert.Equal(t, "cs_open", body.Orders[0].OrderID)
	assert.Empty(t, body.Orders[0].QuoteID, "an order with no accepted quote has no withdrawal yet")
	assert.Equal(t, "anchor-tx-paid", body.Orders[1].PayoutReference)
	assert.Equal(t, "0.5000000", body.Orders[1].FeeTotal)
}

func TestOrderGetCarriesSAPStatus(t *testing.T) {
	rec := httptest.NewRecorder()
	ordersFixture(t).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/merchants/m1/orders/cs_paid", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	var v OrderView
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &v))
	assert.Equal(t, "completed", v.Status)
	assert.Equal(t, "abc123", v.StellarTxHash)
	assert.Equal(t, "14700.00", v.AmountOut)
}

func TestOrderGetRefusesAnotherMerchant(t *testing.T) {
	rec := httptest.NewRecorder()
	ordersFixture(t).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/merchants/m1/orders/cs_other", nil))
	assert.Equal(t, http.StatusNotFound, rec.Code)
}
