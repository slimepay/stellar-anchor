package webhook

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/go-chi/chi"
	"github.com/rs/zerolog/log"
)

// Handler lets an operator read the delivery record for a transaction. It must
// sit behind auth.RequireAdminAuth. Signing secrets are never returned.
type Handler struct{ store Store }

func NewHandler(store Store) *Handler { return &Handler{store: store} }

func (h *Handler) Routes(r chi.Router) {
	r.Get("/admin/webhooks/transactions/{id}/deliveries", h.deliveries)
}

type attemptJSON struct {
	At         time.Time `json:"at"`
	StatusCode int       `json:"status_code"`
	Error      string    `json:"error,omitempty"`
}

type deliveryJSON struct {
	EventID    string          `json:"event_id"`
	PartnerID  string          `json:"partner_id"`
	URL        string          `json:"url"`
	Status     string          `json:"status"`
	Attempts   int             `json:"attempts"`
	LastStatus int             `json:"last_status"`
	LastError  string          `json:"last_error,omitempty"`
	CreatedAt  time.Time       `json:"created_at"`
	Body       json.RawMessage `json:"body"`
	History    []attemptJSON   `json:"history"`
}

func (h *Handler) deliveries(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if id == "" || len(id) > 64 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid transaction id"})
		return
	}
	ds, attempts, err := h.store.ForTransaction(r.Context(), id)
	if err != nil {
		log.Error().Err(err).Str("tx", id).Msg("webhook: failed to read deliveries")
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
		return
	}
	byEvent := map[string][]attemptJSON{}
	for _, a := range attempts {
		byEvent[a.EventID] = append(byEvent[a.EventID], attemptJSON{At: a.At, StatusCode: a.StatusCode, Error: a.Error})
	}
	out := make([]deliveryJSON, 0, len(ds))
	for _, d := range ds {
		hist := byEvent[d.EventID]
		if hist == nil {
			hist = []attemptJSON{}
		}
		out = append(out, deliveryJSON{EventID: d.EventID, PartnerID: d.PartnerID, URL: d.URL, Status: d.Status,
			Attempts: d.Attempts, LastStatus: d.LastStatus, LastError: d.LastError, CreatedAt: d.CreatedAt,
			Body: json.RawMessage(d.Body), History: hist})
	}
	writeJSON(w, http.StatusOK, map[string]any{"transaction_id": id, "deliveries": out})
}
