package webhook

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDeliveryRecordForTransaction(t *testing.T) {
	f := setup(t, http.StatusOK)
	f.svc.StatusChanged(ctx, change("completed", f.now))
	f.svc.Deliver(ctx)

	r := chi.NewRouter()
	NewHandler(f.store).Routes(r)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/admin/webhooks/transactions/tx-31/deliveries", nil))
	require.Equal(t, http.StatusOK, rec.Code)

	var got struct {
		TransactionID string `json:"transaction_id"`
		Deliveries    []struct {
			EventID    string   `json:"event_id"`
			Status     string   `json:"status"`
			LastStatus int      `json:"last_status"`
			Body       Envelope `json:"body"`
			History    []struct {
				StatusCode int `json:"status_code"`
			} `json:"history"`
		} `json:"deliveries"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	require.Len(t, got.Deliveries, 1)
	d := got.Deliveries[0]
	assert.Equal(t, DeliveryDelivered, d.Status)
	assert.Equal(t, http.StatusOK, d.LastStatus)
	assert.Equal(t, EventCompleted, d.Body.Type)
	assert.Equal(t, "tx-31", d.Body.Data.TransactionID)
	require.Len(t, d.History, 1)
	assert.Equal(t, http.StatusOK, d.History[0].StatusCode)
	assert.NotContains(t, rec.Body.String(), f.secret, "the signing secret is never returned")

	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/admin/webhooks/transactions/other/deliveries", nil))
	assert.JSONEq(t, `{"transaction_id":"other","deliveries":[]}`, rec.Body.String())
}
