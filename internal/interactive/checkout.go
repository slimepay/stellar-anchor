package interactive

import (
	"context"
	"errors"
	"net/http"
	"time"

	"aidmedium/stellar-anchor/internal/checkout"
	"aidmedium/stellar-anchor/internal/quote"
	"aidmedium/stellar-anchor/internal/withdrawal"

	"github.com/rs/zerolog/log"
)

// timeNow is the page's clock, replaced in tests.
var timeNow = time.Now

// Checkout binds orders to transactions and says who a merchant's payee is.
type Checkout interface {
	Bind(ctx context.Context, token, txID, asset, shopper string) (*checkout.Order, error)
	ForTransaction(ctx context.Context, txID string) (*checkout.Order, error)
	Bound(ctx context.Context, txID string) bool
	Payee(ctx context.Context, merchantID string) (*withdrawal.Payee, error)
}

// OrderView is what the checkout page shows about the order.
type OrderView struct {
	MerchantName string
	OrderID      string
	AmountNGN    string
}

// EnableCheckout turns on checkout mode: a withdrawal opened with a signed
// order pays the merchant's verified payee a fixed naira amount. It needs the
// quote step. merchantPaysFee takes the fee out of what the merchant receives.
func (h *Handler) EnableCheckout(c Checkout, merchantPaysFee bool) {
	h.checkout, h.merchantPaysFee = c, merchantPaysFee
}

func orderRef(o *checkout.Order) string { return "order:" + o.OrderID }

// showCheckout binds the order on the first visit and shows its quote. The
// amount and payee come from the signed order, never from the page.
func (h *Handler) showCheckout(w http.ResponseWriter, r *http.Request, s *session, token string) {
	var o *checkout.Order
	var err error
	if token != "" {
		o, err = h.checkout.Bind(r.Context(), token, s.tx.ID, withdrawal.TransactionAsset(s.tx), s.account)
	} else {
		o, err = h.checkout.ForTransaction(r.Context(), s.tx.ID)
	}
	if !h.checkoutOK(w, s, err) {
		return
	}
	h.offerCheckoutQuote(w, r, s, o, "")
}

func (h *Handler) offerCheckoutQuote(w http.ResponseWriter, r *http.Request, s *session, o *checkout.Order, notice string) {
	s.order = &OrderView{MerchantName: o.MerchantName, OrderID: o.OrderID, AmountNGN: o.AmountNGN}
	req := quote.Request{
		Type:      quote.TypeFirm,
		SellAsset: o.Asset,
		BuyAsset:  quote.AssetNGN,
		ClientID:  s.account,
		Reference: orderRef(o),
	}
	if h.merchantPaysFee {
		req.GrossBuyAmount = o.AmountNGN
	} else {
		req.BuyAmount = o.AmountNGN
	}
	q, err := h.quotes.Price(r.Context(), req)
	if err != nil {
		h.result(w, http.StatusOK, resultData{Title: "Checkout unavailable", Message: quoteErrorMessage(err, s)})
		return
	}
	h.renderQuote(w, s, q, notice, "")
}

func (h *Handler) submitCheckout(w http.ResponseWriter, r *http.Request, s *session) {
	o, err := h.checkout.ForTransaction(r.Context(), s.tx.ID)
	if !h.checkoutOK(w, s, err) {
		return
	}
	s.order = &OrderView{MerchantName: o.MerchantName, OrderID: o.OrderID, AmountNGN: o.AmountNGN}
	if r.PostForm.Get("step") != stepAccept {
		h.offerCheckoutQuote(w, r, s, o, "")
		return
	}

	q, err := h.quotes.Get(r.Context(), r.PostForm.Get("quote_id"))
	if err != nil || q.Reference != orderRef(o) || q.ClientID != s.account || q.SellAsset != o.Asset {
		h.result(w, http.StatusBadRequest, resultData{Title: "Quote not found", Message: errQuoteNotUsable.Msg})
		return
	}
	if q.Expired(timeNow()) {
		h.offerCheckoutQuote(w, r, s, o, "The quote expired. Check the new rate and accept again.")
		return
	}
	payee, err := h.checkout.Payee(r.Context(), o.MerchantID)
	if !h.checkoutOK(w, s, err) {
		return
	}
	payee.OrderID = o.OrderID
	h.startQuoted(w, r, s, q, withdrawal.Options{Payee: payee}, func(msg string) {
		h.renderQuote(w, s, q, "", msg)
	})
}

// checkoutOK shows the shopper why the checkout cannot go on.
func (h *Handler) checkoutOK(w http.ResponseWriter, s *session, err error) bool {
	if err == nil {
		return true
	}
	var uerr *checkout.UserError
	switch {
	case errors.As(err, &uerr):
		h.result(w, http.StatusOK, resultData{Title: "Checkout unavailable", Message: uerr.Msg})
	case errors.Is(err, checkout.ErrNotFound):
		h.result(w, http.StatusBadRequest, resultData{Title: "Checkout unavailable", Message: "Start again from the merchant's page."})
	default:
		log.Error().Err(err).Str("tx", s.tx.ID).Msg("interactive: checkout failed")
		h.result(w, http.StatusBadGateway, resultData{Title: "Something went wrong", Message: "Please try again in a moment."})
	}
	return false
}
