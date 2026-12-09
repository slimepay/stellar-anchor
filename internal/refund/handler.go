package refund

import (
	"encoding/json"
	"errors"
	"net/http"
	"regexp"

	"aidmedium/stellar-anchor/internal/auth"
	"aidmedium/stellar-anchor/internal/chain"

	"github.com/go-chi/chi"
	"github.com/rs/zerolog/log"
)

var hashPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// Handler is core's admin API for the review. It must sit behind
// auth.RequireAdminAuth, which names the admin making each call.
type Handler struct{ svc *Service }

func NewHandler(svc *Service) *Handler { return &Handler{svc: svc} }

func (h *Handler) Routes(r chi.Router) {
	r.Get("/admin/refunds", h.list)
	r.Post("/admin/refunds/{hash}/mark", h.mark)
	r.Post("/admin/refunds/{hash}/approve", h.approve)
	r.Get("/admin/refunds/{hash}/instruction", h.instruction)
	r.Post("/admin/refunds/{hash}/sent", h.sent)
}

func (h *Handler) list(w http.ResponseWriter, r *http.Request) {
	var statuses []Status
	if s := r.URL.Query().Get("status"); s != "" {
		statuses = []Status{Status(s)}
	}
	out, err := h.svc.List(r.Context(), statuses)
	if err != nil {
		h.fail(w, err)
		return
	}
	if out == nil {
		out = []Payment{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"payments": out})
}

func (h *Handler) mark(w http.ResponseWriter, r *http.Request) {
	hash, ok := pathHash(w, r)
	if !ok {
		return
	}
	p, err := h.svc.Mark(r.Context(), hash, auth.Admin(r.Context()))
	if err != nil {
		h.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func (h *Handler) approve(w http.ResponseWriter, r *http.Request) {
	hash, ok := pathHash(w, r)
	if !ok {
		return
	}
	in, err := h.svc.Approve(r.Context(), hash, auth.Admin(r.Context()))
	if err != nil {
		h.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, in)
}

// instruction repeats what core must send for an approved refund, so a refund
// that failed to submit after approval can be retried without a new approval.
func (h *Handler) instruction(w http.ResponseWriter, r *http.Request) {
	hash, ok := pathHash(w, r)
	if !ok {
		return
	}
	in, err := h.svc.Instruction(r.Context(), hash)
	if err != nil {
		h.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, in)
}

func (h *Handler) sent(w http.ResponseWriter, r *http.Request) {
	hash, ok := pathHash(w, r)
	if !ok {
		return
	}
	var body struct {
		RefundTxHash string `json:"refund_tx_hash"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body); err != nil || !hashPattern.MatchString(body.RefundTxHash) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "refund_tx_hash must be a transaction hash"})
		return
	}
	p, err := h.svc.Sent(r.Context(), hash, body.RefundTxHash, auth.Admin(r.Context()))
	if err != nil {
		h.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func pathHash(w http.ResponseWriter, r *http.Request) (string, bool) {
	hash := chi.URLParam(r, "hash")
	if !hashPattern.MatchString(hash) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid transaction hash"})
		return "", false
	}
	return hash, true
}

func (h *Handler) fail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrNotFound), errors.Is(err, chain.ErrNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
	case errors.Is(err, ErrState), errors.Is(err, ErrSameAdmin), errors.Is(err, ErrNowMatched):
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
	case errors.Is(err, ErrBadRefund), errors.Is(err, ErrNoAdmin):
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
	default:
		log.Error().Err(err).Msg("refund review request failed")
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
