package tracker

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMonitoringAPI(t *testing.T) {
	f := setup(time.Time{})
	f.set("tx-1", "24", "pending_user_transfer_start")
	f.set("tx-2", "31", "pending_receiver")
	f.tr.Tick(ctx)
	assert.True(t, f.tr.ExpectingPayment(ctx))

	r := chi.NewRouter()
	NewHandler(f.tr).Routes(r)
	get := func(path string) map[string]any {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		require.Equal(t, http.StatusOK, w.Code)
		var out map[string]any
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
		return out
	}

	sum := get("/admin/monitoring/summary?days=3")
	assert.EqualValues(t, 3, sum["days"])
	open := sum["open_by_sep_and_status"].(map[string]any)
	assert.EqualValues(t, 1, open["24"].(map[string]any)["pending_user_transfer_start"])
	assert.EqualValues(t, 1, open["31"].(map[string]any)["pending_receiver"])
	list := sum["open"].([]any)
	require.Len(t, list, 2, "the summary lists the open transactions behind the counts")
	assert.Contains(t, []string{"tx-1", "tx-2"}, list[0].(map[string]any)["transaction_id"])

	hist := get("/admin/monitoring/transactions/tx-2/history")
	assert.Equal(t, "31", hist["sep"])
	assert.Len(t, hist["history"], 1)
	assert.Empty(t, get("/admin/monitoring/transactions/none/history")["history"])

	f.p.txs["tx-1"].Status = "completed"
	f.tr.Tick(ctx)
	assert.False(t, f.tr.ExpectingPayment(ctx))
}
