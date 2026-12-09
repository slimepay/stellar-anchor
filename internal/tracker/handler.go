package tracker

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"time"

	"aidmedium/stellar-anchor/internal/sap"

	"github.com/go-chi/chi"
	"github.com/rs/zerolog/log"
)

// ExpectingPayment reports whether a tracked transaction is waiting on an
// on-chain payment, for the observer silence alert.
func (t *Tracker) ExpectingPayment(ctx context.Context) bool {
	open, err := t.store.OpenStates(ctx)
	if err != nil {
		return true
	}
	for _, s := range open {
		if s.Status == sap.StatusPendingUserTransferStart || s.Status == sap.StatusPendingSender {
			return true
		}
	}
	return false
}

// Handler is the monitoring API core's admin dashboard reads. It must sit
// behind auth.RequireAdminAuth.
type Handler struct{ t *Tracker }

func NewHandler(t *Tracker) *Handler { return &Handler{t: t} }

func (h *Handler) Routes(r chi.Router) {
	r.Get("/admin/monitoring/summary", h.summary)
	r.Get("/admin/monitoring/transactions/{id}/history", h.history)
}

type latencyJSON struct {
	Count                int     `json:"count"`
	PaymentToPayoutP50   float64 `json:"payment_to_payout_p50_seconds"`
	PaymentToPayoutP95   float64 `json:"payment_to_payout_p95_seconds"`
	PayoutToCompleteP50  float64 `json:"payout_to_complete_p50_seconds"`
	PayoutToCompleteP95  float64 `json:"payout_to_complete_p95_seconds"`
	PaymentToCompleteP50 float64 `json:"payment_to_complete_p50_seconds"`
	PaymentToCompleteP95 float64 `json:"payment_to_complete_p95_seconds"`
}

func (h *Handler) summary(w http.ResponseWriter, r *http.Request) {
	days, err := strconv.Atoi(r.URL.Query().Get("days"))
	if err != nil || days < 1 || days > 90 {
		days = 7
	}
	s, err := h.t.Summarise(r.Context(), h.t.now().Add(-time.Duration(days)*24*time.Hour))
	if err != nil {
		h.fail(w, err)
		return
	}
	open, err := h.t.store.OpenStates(r.Context())
	if err != nil {
		h.fail(w, err)
		return
	}
	counts := map[string]map[string]int{}
	stuck := 0
	list := make([]openJSON, 0, len(open))
	for _, st := range open {
		list = append(list, openJSON{TransactionID: st.TransactionID, Sep: st.Sep, Status: st.Status,
			Since: st.Since, PayoutRef: st.PayoutRef, Stuck: st.StuckAlerted})
		if counts[st.Sep] == nil {
			counts[st.Sep] = map[string]int{}
		}
		counts[st.Sep][st.Status]++
		if st.StuckAlerted {
			stuck++
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"days": days,
		"latency": latencyJSON{Count: s.Count,
			PaymentToPayoutP50: s.PaymentToPayoutP50.Seconds(), PaymentToPayoutP95: s.PaymentToPayoutP95.Seconds(),
			PayoutToCompleteP50: s.PayoutToCompleteP50.Seconds(), PayoutToCompleteP95: s.PayoutToCompleteP95.Seconds(),
			PaymentToCompleteP50: s.PaymentToCompleteP50.Seconds(), PaymentToCompleteP95: s.PaymentToCompleteP95.Seconds()},
		"open_by_sep_and_status": counts,
		"stuck":                  stuck,
		"open":                   oldestFirst(list, 100),
	})
}

// openJSON is one transaction still in a non-final status, so the dashboard
// can list what the counts are made of.
type openJSON struct {
	TransactionID string    `json:"transaction_id"`
	Sep           string    `json:"sep"`
	Status        string    `json:"status"`
	Since         time.Time `json:"since"`
	PayoutRef     string    `json:"payout_ref,omitempty"`
	Stuck         bool      `json:"stuck"`
}

func oldestFirst(list []openJSON, limit int) []openJSON {
	sort.Slice(list, func(i, j int) bool { return list[i].Since.Before(list[j].Since) })
	if len(list) > limit {
		list = list[:limit]
	}
	return list
}

type changeJSON struct {
	From      string    `json:"from"`
	To        string    `json:"to"`
	At        time.Time `json:"at"`
	PayoutRef string    `json:"payout_ref,omitempty"`
	Source    string    `json:"source"`
}

func (h *Handler) history(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if id == "" || len(id) > 64 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid transaction id"})
		return
	}
	hist, err := h.t.History(r.Context(), id)
	if err != nil && !errors.Is(err, ErrNotFound) {
		h.fail(w, err)
		return
	}
	out := make([]changeJSON, 0, len(hist))
	sep := ""
	for _, c := range hist {
		sep = c.Sep
		out = append(out, changeJSON{From: c.From, To: c.To, At: c.At, PayoutRef: c.PayoutRef, Source: c.Source})
	}
	writeJSON(w, http.StatusOK, map[string]any{"transaction_id": id, "sep": sep, "history": out})
}

func (h *Handler) fail(w http.ResponseWriter, err error) {
	log.Error().Err(err).Msg("monitoring request failed")
	writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
