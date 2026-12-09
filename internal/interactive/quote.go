package interactive

import (
	"context"
	"errors"
	"html/template"
	"net/http"

	"aidmedium/stellar-anchor/internal/customer"
	"aidmedium/stellar-anchor/internal/quote"
	"aidmedium/stellar-anchor/internal/withdrawal"

	"github.com/rs/zerolog/log"
)

var (
	errQuoteNotUsable = &quote.UserError{Msg: "This quote cannot be used here. Start again from your wallet."}
	errWalletExpired  = &quote.UserError{Msg: "The quote from your wallet has expired. Go back to your wallet for a new one."}
)

// pageQuote is the firm quote for this withdrawal: the one the wallet attached,
// or a new one for the amount the user entered.
func (h *Handler) pageQuote(ctx context.Context, s *session, amount string) (*quote.Quote, error) {
	if id := s.walletQuote(); id != "" {
		q, err := h.quotes.Get(ctx, id)
		if errors.Is(err, quote.ErrNotFound) {
			return nil, errQuoteNotUsable
		}
		if err != nil {
			return nil, err
		}
		if q.Expired(timeNow()) {
			return nil, errWalletExpired
		}
		return q, nil
	}
	return h.quotes.Price(ctx, quote.Request{
		Type:       quote.TypeFirm,
		SellAsset:  withdrawal.TransactionAsset(s.tx),
		BuyAsset:   quote.AssetNGN,
		SellAmount: amount,
		ClientID:   s.account,
	})
}

// offerQuote shows a firm quote for the user to accept, or the form again with
// the reason no quote could be given.
func (h *Handler) offerQuote(w http.ResponseWriter, r *http.Request, s *session, c *customer.Customer, amount string, values map[string]string, notice string) {
	q, err := h.pageQuote(r.Context(), s, amount)
	if err != nil {
		h.withdraw(w, r, s, c, amount, values, quoteErrorMessage(err, s))
		return
	}
	h.renderQuote(w, s, q, notice, "")
}

func (h *Handler) renderQuote(w http.ResponseWriter, s *session, q *quote.Quote, notice, msg string) {
	h.render(w, "quote.html", msg, pageData{
		TransactionID: s.tx.ID,
		Token:         s.token,
		AssetCode:     assetCode(q.SellAsset),
		AssetName:     assetName(q.SellAsset),
		Quote:         q,
		ExpiresUnix:   q.ExpiresAt.Unix(),
		Notice:        notice,
		Error:         msg,
		Script:        template.JS(countdownScript),
		Order:         s.order,
	})
}

// submitAccept starts the withdrawal on the quote the user accepted. An
// expired page quote is replaced and shown again; nothing is asked of SAP
// until a live quote is accepted.
func (h *Handler) submitAccept(w http.ResponseWriter, r *http.Request, s *session) {
	c := h.lookup(r, s)
	if !c.IdentityVerified() {
		h.identity(w, s, c, saved(c, identityForm), "Verify your identity before you withdraw.", true)
		return
	}
	q, ok := h.acceptedQuote(w, r, s)
	if !ok {
		return
	}
	if q.Expired(timeNow()) {
		if s.walletQuote() != "" {
			h.result(w, http.StatusOK, resultData{Title: "Quote expired", Message: errWalletExpired.Msg})
			return
		}
		h.offerQuote(w, r, s, c, q.SellAmount, saved(c, bankForm), "The quote expired. Check the new rate and accept again.")
		return
	}
	h.startQuoted(w, r, s, q, withdrawal.Options{Quote: q}, func(msg string) {
		h.withdraw(w, r, s, c, q.SellAmount, saved(c, bankForm), msg)
	})
}

// acceptedQuote loads the quote the form posted and checks it belongs to this
// session: the wallet's own quote, or one the page made for this account.
func (h *Handler) acceptedQuote(w http.ResponseWriter, r *http.Request, s *session) (*quote.Quote, bool) {
	id := r.PostForm.Get("quote_id")
	q, err := h.quotes.Get(r.Context(), id)
	if err != nil || id == "" {
		h.result(w, http.StatusBadRequest, resultData{Title: "Quote not found", Message: errQuoteNotUsable.Msg})
		return nil, false
	}
	mine := q.ClientID == s.account && q.SellAsset == withdrawal.TransactionAsset(s.tx) && q.Reference == ""
	if wq := s.walletQuote(); wq != "" {
		mine = q.ID == wq
	}
	if !mine || (q.TransactionID != "" && q.TransactionID != s.tx.ID) {
		h.result(w, http.StatusBadRequest, resultData{Title: "Quote not found", Message: errQuoteNotUsable.Msg})
		return nil, false
	}
	return q, true
}

// startQuoted binds the quote to the transaction and starts the withdrawal.
// fail shows a problem the user can fix.
func (h *Handler) startQuoted(w http.ResponseWriter, r *http.Request, s *session, q *quote.Quote, opts withdrawal.Options, fail func(msg string)) {
	bound, err := h.quotes.Use(r.Context(), q.ID, s.tx.ID)
	var qerr *quote.UserError
	switch {
	case errors.As(err, &qerr):
		h.result(w, http.StatusOK, resultData{Title: "Quote not available", Message: qerr.Msg})
		return
	case err != nil:
		log.Error().Err(err).Str("tx", s.tx.ID).Msg("interactive: failed to bind quote")
		fail("We could not start the withdrawal. Please try again.")
		return
	}
	opts.Quote = bound

	wd, err := h.starter.StartWith(r.Context(), s.tx, s.account, s.memo, bound.SellAmount, opts)
	var uerr *withdrawal.UserError
	switch {
	case errors.As(err, &uerr):
		fail(uerr.Msg)
		return
	case err != nil:
		log.Error().Err(err).Str("tx", s.tx.ID).Msg("interactive: failed to start quoted withdrawal")
		fail("We could not start the withdrawal. Please try again.")
		return
	}
	h.result(w, http.StatusOK, resultData{
		Title:   "Almost done",
		Message: "Return to your wallet and confirm the payment. Your wallet already has the destination and memo.",
		W:       wd,
		Asset:   assetCode(wd.Asset),
	})
}

func quoteErrorMessage(err error, s *session) string {
	var qerr *quote.UserError
	switch {
	case errors.As(err, &qerr):
		return qerr.Msg
	case errors.Is(err, quote.ErrNoRate):
		return "We cannot get a live rate right now. Please try again in a minute."
	}
	log.Error().Err(err).Str("tx", s.tx.ID).Msg("interactive: failed to quote")
	return "We could not get a quote. Please try again."
}
