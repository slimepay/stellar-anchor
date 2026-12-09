package chain

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const recordedTx = `{
  "id": "abc123",
  "hash": "abc123",
  "successful": true,
  "ledger": 501234,
  "created_at": "2026-12-14T10:15:30Z",
  "memo_type": "id",
  "memo": "777"
}`

const recordedTxPayments = `{
  "_embedded": {"records": [{
    "id": "2150000001",
    "paging_token": "2150000001",
    "transaction_successful": true,
    "type": "payment",
    "type_i": 1,
    "transaction_hash": "abc123",
    "asset_type": "credit_alphanum4",
    "asset_code": "USDC",
    "asset_issuer": "GISSUER",
    "from": "GUSER",
    "to": "GDIST",
    "amount": "10.0000000"
  }]}
}`

const recordedAccountPayments = `{
  "_embedded": {"records": [{
    "id": "2150000001",
    "paging_token": "2150000001",
    "transaction_successful": true,
    "type": "payment",
    "type_i": 1,
    "transaction_hash": "abc123",
    "asset_type": "native",
    "from": "GUSER",
    "to": "GDIST",
    "amount": "5.0000000",
    "transaction": {"id": "abc123", "hash": "abc123", "successful": true, "created_at": "2026-12-14T10:15:30Z", "memo_type": "id", "memo": "777"}
  }]}
}`

func horizonServer(t *testing.T) *Horizon {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/hal+json")
		switch {
		case r.URL.Path == "/transactions/abc123":
			_, _ = w.Write([]byte(recordedTx))
		case r.URL.Path == "/transactions/abc123/payments":
			_, _ = w.Write([]byte(recordedTxPayments))
		case strings.HasPrefix(r.URL.Path, "/accounts/GDIST/payments"):
			_, _ = w.Write([]byte(recordedAccountPayments))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return NewHorizon(srv.URL + "/")
}

func TestTransactionClosedAt(t *testing.T) {
	tx, err := horizonServer(t).Transaction(context.Background(), "abc123")
	require.NoError(t, err)

	want := time.Date(2026, 12, 14, 10, 15, 30, 0, time.UTC)
	assert.Equal(t, want, tx.ClosedAt)
	require.Len(t, tx.Payments, 1)
	assert.Equal(t, want, tx.Payments[0].ClosedAt)
	assert.Equal(t, "stellar:USDC:GISSUER", tx.Payments[0].Asset)
	assert.Equal(t, "777", tx.Memo)
}

func TestIncomingPaymentsClosedAtAndCursor(t *testing.T) {
	pays, next, err := horizonServer(t).IncomingPayments(context.Background(), "GDIST", "", 200)
	require.NoError(t, err)

	require.Len(t, pays, 1)
	assert.Equal(t, time.Date(2026, 12, 14, 10, 15, 30, 0, time.UTC), pays[0].ClosedAt)
	assert.Equal(t, "2150000001", pays[0].Cursor)
	assert.Equal(t, "777", pays[0].Memo)
	assert.Equal(t, "2150000001", next)
}
