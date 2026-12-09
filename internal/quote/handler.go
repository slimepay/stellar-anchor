package quote

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/rs/zerolog/log"
)

type rateFee struct {
	Total   string      `json:"total"`
	Asset   string      `json:"asset"`
	Details []FeeDetail `json:"details,omitempty"`
}

type rateBody struct {
	ID         string   `json:"id,omitempty"`
	ExpiresAt  string   `json:"expires_at,omitempty"`
	Price      string   `json:"price"`
	SellAmount string   `json:"sell_amount"`
	BuyAmount  string   `json:"buy_amount"`
	Fee        *rateFee `json:"fee"`
}

// RateHandler serves SAP's GET /rate callback. It must sit behind the SAP
// callback auth middleware.
func RateHandler(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		req := Request{
			Type:       q.Get("type"),
			SellAsset:  q.Get("sell_asset"),
			BuyAsset:   q.Get("buy_asset"),
			SellAmount: q.Get("sell_amount"),
			BuyAmount:  q.Get("buy_amount"),
			ClientID:   q.Get("client_id"),
		}
		if v := q.Get("expire_after"); v != "" {
			t, err := time.Parse(time.RFC3339, v)
			if err != nil {
				writeError(w, http.StatusUnprocessableEntity, "expire_after must be an ISO 8601 time")
				return
			}
			req.ExpireAfter = t
		}

		quote, err := svc.Price(r.Context(), req)
		var uerr *UserError
		switch {
		case errors.As(err, &uerr):
			writeError(w, http.StatusUnprocessableEntity, uerr.Msg)
			return
		case errors.Is(err, ErrNoRate):
			writeError(w, http.StatusUnprocessableEntity, ErrNoRate.Error())
			return
		case err != nil:
			log.Error().Err(err).Msg("rate callback failed")
			writeError(w, http.StatusInternalServerError, "could not price the request")
			return
		}

		body := rateBody{
			Price:      quote.Price,
			SellAmount: quote.SellAmount,
			BuyAmount:  quote.BuyAmount,
			Fee:        &rateFee{Total: quote.FeeTotal, Asset: quote.FeeAsset, Details: quote.FeeDetails},
		}
		if quote.Type == TypeFirm {
			body.ID = quote.ID
			body.ExpiresAt = quote.ExpiresAt.UTC().Format(time.RFC3339)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"rate": body})
	}
}

func writeError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}
