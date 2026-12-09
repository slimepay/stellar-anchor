// Package sep10guard sits in front of SAP's SEP-10 POST /auth and refuses a
// signed challenge that was already exchanged for a token (3.11). The key is
// the challenge transaction's hash, which does not cover signatures, so a
// re-signed copy of the same challenge is refused too.
package sep10guard

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/http/httputil"
	"net/url"
	"time"

	"github.com/rs/zerolog/log"
	"github.com/stellar/go-stellar-sdk/txnbuild"
)

// TTL is how long a used challenge is remembered when it has no time bound.
// SAP's challenges live 15 minutes (auth_timeout 900).
const TTL = 15 * time.Minute

var ErrUsed = errors.New("challenge already used")

type Store interface {
	// Reserve records hash until expires and returns ErrUsed if it is held.
	Reserve(ctx context.Context, hash string, expires time.Time) error
	Release(ctx context.Context, hash string) error
}

type Guard struct {
	store      Store
	passphrase string
	proxy      *httputil.ReverseProxy
	now        func() time.Time
}

// New forwards to upstream, SAP's SEP server.
func New(store Store, passphrase string, upstream *url.URL) *Guard {
	return &Guard{store: store, passphrase: passphrase, proxy: httputil.NewSingleHostReverseProxy(upstream), now: time.Now}
}

func (g *Guard) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		g.proxy.ServeHTTP(w, r)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
	if err != nil {
		writeError(w, http.StatusBadRequest, "request body is too large")
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	r.ContentLength = int64(len(body))

	hash, expires, ok := g.challenge(r.Header.Get("Content-Type"), body)
	if !ok {
		// SAP parses the same bytes and refuses what cannot be read.
		g.proxy.ServeHTTP(w, r)
		return
	}
	if err := g.store.Reserve(r.Context(), hash, expires); errors.Is(err, ErrUsed) {
		writeError(w, http.StatusBadRequest, "this challenge has already been used, request a new one")
		return
	} else if err != nil {
		log.Error().Err(err).Msg("sep10 guard: failed to record challenge")
		writeError(w, http.StatusServiceUnavailable, "try again")
		return
	}

	rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
	g.proxy.ServeHTTP(rec, r)
	if rec.status >= 300 {
		// No token was issued, so the challenge may be tried again.
		if err := g.store.Release(context.WithoutCancel(r.Context()), hash); err != nil {
			log.Error().Err(err).Msg("sep10 guard: failed to release challenge")
		}
	}
}

// challenge reads the transaction from a JSON or form body and returns its
// hash and when to forget it.
func (g *Guard) challenge(contentType string, body []byte) (string, time.Time, bool) {
	var xdr string
	mt, _, _ := mime.ParseMediaType(contentType)
	switch mt {
	case "application/json":
		var v struct {
			Transaction string `json:"transaction"`
		}
		if json.Unmarshal(body, &v) != nil {
			return "", time.Time{}, false
		}
		xdr = v.Transaction
	case "application/x-www-form-urlencoded":
		vals, err := url.ParseQuery(string(body))
		if err != nil {
			return "", time.Time{}, false
		}
		xdr = vals.Get("transaction")
	default:
		return "", time.Time{}, false
	}
	if xdr == "" {
		return "", time.Time{}, false
	}
	parsed, err := txnbuild.TransactionFromXDR(xdr)
	if err != nil {
		return "", time.Time{}, false
	}
	tx, ok := parsed.Transaction()
	if !ok {
		return "", time.Time{}, false
	}
	h, err := tx.Hash(g.passphrase)
	if err != nil {
		return "", time.Time{}, false
	}
	expires := g.now().Add(TTL)
	if max := tx.Timebounds().MaxTime; max > 0 {
		if t := time.Unix(max, 0).Add(time.Minute); t.After(expires) {
			expires = t
		}
	}
	return hex.EncodeToString(h[:]), expires, true
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(code int) {
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}
