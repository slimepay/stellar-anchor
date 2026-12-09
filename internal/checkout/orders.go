package checkout

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"time"

	"aidmedium/stellar-anchor/internal/sap"
	"aidmedium/stellar-anchor/internal/withdrawal"

	"github.com/go-chi/chi"
	"github.com/rs/zerolog/log"
)

// OrderReader finds bound orders, for the merchant orders API.
type OrderReader interface {
	ForOrder(ctx context.Context, orderID string) (*Order, error)
	ForMerchant(ctx context.Context, merchantID string, limit int) ([]Order, error)
}

type WithdrawalReader interface {
	Get(ctx context.Context, transactionID string) (*withdrawal.Withdrawal, error)
}

type TransactionReader interface {
	GetTransaction(ctx context.Context, id string) (*sap.Transaction, error)
}

// OrdersHandler lets core show a merchant its Stellar checkouts and settle a
// checkout session once SAP has completed it. It is read only and must sit
// behind auth.RequireMerchantAuth.
type OrdersHandler struct {
	orders       OrderReader
	withdrawals  WithdrawalReader
	transactions TransactionReader
}

func NewOrdersHandler(orders OrderReader, withdrawals WithdrawalReader, transactions TransactionReader) *OrdersHandler {
	return &OrdersHandler{orders: orders, withdrawals: withdrawals, transactions: transactions}
}

func (h *OrdersHandler) Routes(r chi.Router) {
	r.Get("/merchants/{merchantID}/orders", h.list)
	r.Get("/merchants/{merchantID}/orders/{orderID}", h.get)
}

var orderIDPattern = regexp.MustCompile(`^[A-Za-z0-9_:-]{1,128}$`)

// OrderView is one checkout as core sees it. Status is SAP's status, and is
// only filled in for a single order.
type OrderView struct {
	OrderID         string     `json:"order_id"`
	MerchantID      string     `json:"merchant_id"`
	AmountNGN       string     `json:"amount_ngn"`
	Asset           string     `json:"asset"`
	TransactionID   string     `json:"transaction_id"`
	Shopper         string     `json:"shopper"`
	BoundAt         time.Time  `json:"bound_at"`
	Status          string     `json:"status,omitempty"`
	AmountIn        string     `json:"amount_in,omitempty"`
	AmountOut       string     `json:"amount_out,omitempty"`
	FeeTotal        string     `json:"fee_total,omitempty"`
	FeeAsset        string     `json:"fee_asset,omitempty"`
	QuoteID         string     `json:"quote_id,omitempty"`
	Rate            string     `json:"rate,omitempty"`
	PayoutReference string     `json:"payout_reference,omitempty"`
	PayoutStatus    string     `json:"payout_status,omitempty"`
	StellarTxHash   string     `json:"stellar_transaction_hash,omitempty"`
	CompletedAt     *time.Time `json:"completed_at,omitempty"`
}

func (h *OrdersHandler) view(ctx context.Context, o Order) (OrderView, error) {
	v := OrderView{OrderID: o.OrderID, MerchantID: o.MerchantID, AmountNGN: o.AmountNGN, Asset: o.Asset,
		TransactionID: o.TransactionID, Shopper: o.Shopper, BoundAt: o.BoundAt}
	w, err := h.withdrawals.Get(ctx, o.TransactionID)
	switch {
	case errors.Is(err, withdrawal.ErrNotFound):
		// Bound, but the shopper has not accepted the quote yet.
	case err != nil:
		return v, err
	default:
		v.AmountIn, v.AmountOut, v.FeeTotal, v.FeeAsset = w.AmountIn, w.AmountOut, w.FeeTotal, w.FeeAsset
		v.QuoteID, v.Rate, v.PayoutReference, v.PayoutStatus = w.QuoteID, w.Rate, w.PayoutRef, w.PayoutStatus
	}
	return v, nil
}

func (h *OrdersHandler) list(w http.ResponseWriter, r *http.Request) {
	merchantID := chi.URLParam(r, "merchantID")
	if !merchantIDPattern.MatchString(merchantID) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid merchant id"})
		return
	}
	limit := 50
	if n, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && n > 0 && n <= 200 {
		limit = n
	}
	orders, err := h.orders.ForMerchant(r.Context(), merchantID, limit)
	if err != nil {
		log.Error().Err(err).Msg("checkout orders: list failed")
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
		return
	}
	out := make([]OrderView, 0, len(orders))
	for _, o := range orders {
		v, err := h.view(r.Context(), o)
		if err != nil {
			log.Error().Err(err).Str("order", o.OrderID).Msg("checkout orders: withdrawal lookup failed")
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
			return
		}
		out = append(out, v)
	}
	writeJSON(w, http.StatusOK, map[string]any{"orders": out})
}

func (h *OrdersHandler) get(w http.ResponseWriter, r *http.Request) {
	merchantID, orderID := chi.URLParam(r, "merchantID"), chi.URLParam(r, "orderID")
	if !merchantIDPattern.MatchString(merchantID) || !orderIDPattern.MatchString(orderID) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid merchant or order id"})
		return
	}
	o, err := h.orders.ForOrder(r.Context(), orderID)
	if errors.Is(err, ErrNotFound) || (err == nil && o.MerchantID != merchantID) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such order"})
		return
	}
	if err != nil {
		log.Error().Err(err).Msg("checkout orders: get failed")
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
		return
	}
	v, err := h.view(r.Context(), *o)
	if err == nil {
		var tx *sap.Transaction
		if tx, err = h.transactions.GetTransaction(r.Context(), o.TransactionID); err == nil {
			v.Status, v.CompletedAt = tx.Status, tx.CompletedAt
			for _, st := range tx.StellarTransactions {
				if st.ID != "" {
					v.StellarTxHash = st.ID
				}
			}
		}
	}
	if err != nil {
		log.Error().Err(err).Str("order", orderID).Msg("checkout orders: lookup failed")
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "could not read the transaction"})
		return
	}
	writeJSON(w, http.StatusOK, v)
}
