package checkout

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"

	"aidmedium/stellar-anchor/internal/customer"
	"aidmedium/stellar-anchor/internal/payout"

	"github.com/go-chi/chi"
	"github.com/rs/zerolog/log"
)

// CoreTier1 is the attestation core sends for a merchant who passed tier 1 KYC.
const CoreTier1 = "slimepay-core:tier1"

var merchantIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

type PayeeCustomers interface {
	Lookup(ctx context.Context, account, memo string) (*customer.Customer, error)
	Put(ctx context.Context, req customer.PutRequest) (*customer.Response, error)
}

type Resolver interface {
	ResolveAccount(ctx context.Context, bankCode, accountNumber string) (string, error)
}

// PayeeHandler is the merchant payee API core calls when a merchant sets up
// Stellar checkout. The payee goes through the same Dojah check as any
// withdrawal customer. It must sit behind auth.RequireMerchantAuth.
type PayeeHandler struct {
	customers PayeeCustomers
	banks     Resolver
}

func NewPayeeHandler(customers PayeeCustomers, banks Resolver) *PayeeHandler {
	return &PayeeHandler{customers: customers, banks: banks}
}

func (h *PayeeHandler) Routes(r chi.Router) {
	r.Put("/merchants/{merchantID}/payee", h.put)
	r.Get("/merchants/{merchantID}/payee", h.get)
}

type payeeResponse struct {
	Status      string `json:"status"`
	Message     string `json:"message,omitempty"`
	AccountName string `json:"account_name,omitempty"`
}

var payeeFields = []string{"first_name", "last_name", "email_address", "birth_date", "id_type", "id_number", "bank_number", "bank_account_number", "mobile_number"}

func (h *PayeeHandler) put(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "merchantID")
	if !merchantIDPattern.MatchString(id) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid merchant id"})
		return
	}
	var body map[string]string
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "request body must be a JSON object of strings"})
		return
	}
	fields := map[string]string{}
	for _, f := range payeeFields {
		if v := body[f]; v != "" {
			fields[f] = v
		}
	}

	// Core sends kyc_verified_by only for merchants who passed its tier 1 KYC,
	// and only core holds the merchant API secret this route requires.
	verifiedBy := ""
	if body["kyc_verified_by"] == CoreTier1 {
		verifiedBy = CoreTier1
	}
	resp, err := h.customers.Put(r.Context(), customer.PutRequest{Account: PayeeAccount(id), Fields: fields, VerifiedBy: verifiedBy})
	var verr *customer.ValidationError
	switch {
	case errors.As(err, &verr):
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": verr.Error()})
		return
	case err != nil:
		log.Error().Err(err).Str("merchant", id).Msg("payee: failed to save")
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
		return
	}
	h.respond(w, r, id, resp.Status)
}

func (h *PayeeHandler) get(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "merchantID")
	c, err := h.customers.Lookup(r.Context(), PayeeAccount(id), "")
	if errors.Is(err, customer.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no payee for this merchant"})
		return
	}
	if err != nil {
		log.Error().Err(err).Str("merchant", id).Msg("payee: failed to load")
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
		return
	}
	h.respond(w, r, id, c.Status)
}

// respond reports the payee's status, with the bank's name for the account
// once the payee is accepted.
func (h *PayeeHandler) respond(w http.ResponseWriter, r *http.Request, id, status string) {
	out := payeeResponse{Status: status}
	if status == customer.StatusAccepted {
		c, err := h.customers.Lookup(r.Context(), PayeeAccount(id), "")
		if err == nil {
			name, err := h.banks.ResolveAccount(r.Context(), c.Fields["bank_number"], c.Fields["bank_account_number"])
			var rejected *payout.RejectedError
			switch {
			case errors.As(err, &rejected):
				out.Status, out.Message = customer.StatusNeedsInfo, "the bank account could not be verified"
			case err != nil:
				log.Warn().Err(err).Str("merchant", id).Msg("payee: name enquiry failed")
			default:
				out.AccountName = name
			}
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
