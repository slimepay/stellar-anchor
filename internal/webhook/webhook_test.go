package webhook

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"aidmedium/stellar-anchor/internal/audit"
	"aidmedium/stellar-anchor/internal/sap"
	"aidmedium/stellar-anchor/internal/secure"
	"aidmedium/stellar-anchor/internal/tracker"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var ctx = context.Background()

// The published test vectors. The merchant webhook guide lists the same
// values, so partners can check their verification code against them.
const (
	vectorSecret    = "whsec_test_vector_secret"
	vectorTimestamp = "1799661600"
	vectorBody      = `{"id":"evt_0123456789abcdef01234567","type":"transaction.completed","createdAt":"2027-01-11T10:00:00Z","data":{"transaction_id":"9f1c6c1e-0000-4000-8000-000000000001","status":"completed","payout_reference":"anchor-9f1c6c1e-0000-4000-8000-000000000001"}}`
	vectorSignature = "3747859893549317bae185dc296842826b32d103ac8a729f86695a5869db2f3a"
)

var vectorTime = time.Unix(1799661600, 0)

func TestPublishedVectors(t *testing.T) {
	assert.Equal(t, vectorSignature, Sign(vectorSecret, 1799661600, []byte(vectorBody)))

	t.Run("valid", func(t *testing.T) {
		assert.NoError(t, Verify(vectorSecret, vectorTimestamp, vectorSignature, []byte(vectorBody), vectorTime.Add(time.Minute)))
	})
	t.Run("tampered body", func(t *testing.T) {
		tampered := strings.Replace(vectorBody, "completed", "error", 1)
		assert.ErrorIs(t, Verify(vectorSecret, vectorTimestamp, vectorSignature, []byte(tampered), vectorTime), ErrBadSignature)
	})
	t.Run("expired timestamp", func(t *testing.T) {
		assert.ErrorIs(t, Verify(vectorSecret, vectorTimestamp, vectorSignature, []byte(vectorBody), vectorTime.Add(301*time.Second)), ErrStale)
	})
	t.Run("timestamp from the future", func(t *testing.T) {
		assert.ErrorIs(t, Verify(vectorSecret, vectorTimestamp, vectorSignature, []byte(vectorBody), vectorTime.Add(-301*time.Second)), ErrStale)
	})
	t.Run("wrong secret", func(t *testing.T) {
		assert.ErrorIs(t, Verify("whsec_other", vectorTimestamp, vectorSignature, []byte(vectorBody), vectorTime), ErrBadSignature)
	})
}

type platform struct{ tx *sap.Transaction }

func (p *platform) GetTransaction(context.Context, string) (*sap.Transaction, error) {
	cp := *p.tx
	return &cp, nil
}

type alerts struct{ got []string }

func (a *alerts) Alert(_ context.Context, subject, detail string) {
	a.got = append(a.got, subject+": "+detail)
}

// receiver is a partner endpoint that checks every signature it gets.
type receiver struct {
	mu       sync.Mutex
	secret   string
	status   int
	got      []Envelope
	verified int
}

func (rc *receiver) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	body, _ := io.ReadAll(r.Body)
	if Verify(rc.secret, r.Header.Get(HeaderTimestamp), r.Header.Get(HeaderSignature), body, time.Now()) == nil {
		rc.verified++
	}
	var env Envelope
	_ = json.Unmarshal(body, &env)
	rc.got = append(rc.got, env)
	w.WriteHeader(rc.status)
}

type fixture struct {
	svc      *Service
	store    *MemStore
	partners *Partners
	al       *alerts
	rc       *receiver
	now      time.Time
	secret   string
}

func setup(t *testing.T, status int) *fixture {
	t.Helper()
	box, err := secure.NewBox(make([]byte, 32))
	require.NoError(t, err)
	partners := NewPartners(NewMemPartners(), box, audit.Nop{})
	partners.allowHTTP = true
	rc := &receiver{status: status}
	srv := httptest.NewServer(rc)
	t.Cleanup(srv.Close)
	_, secret, err := partners.Register(ctx, "GPARTNER", srv.URL+"/hooks")
	require.NoError(t, err)
	rc.secret = secret

	tx := &sap.Transaction{ID: "tx-31", Sep: "31", Kind: "receive", Status: "completed", Creator: &sap.StellarID{Account: "GPARTNER"},
		AmountIn: &sap.Amount{Amount: "100", Asset: "stellar:USDC:G"}, AmountOut: &sap.Amount{Amount: "156320.00", Asset: "iso4217:NGN"},
		FeeDetails: &sap.FeeDetails{Total: "2.3", Asset: "stellar:USDC:G"}, ExternalTransactionID: "anchor-tx-31"}
	f := &fixture{store: NewMemStore(), partners: partners, al: &alerts{}, rc: rc, now: time.Now().UTC(), secret: secret}
	f.svc = NewService(partners, f.store, &platform{tx: tx}, f.al)
	f.svc.http = srv.Client()
	f.svc.now = func() time.Time { return f.now }
	return f
}

func change(to string, at time.Time) tracker.Change {
	return tracker.Change{TransactionID: "tx-31", Sep: "31", From: "pending_receiver", To: to, At: at, PayoutRef: "anchor-tx-31"}
}

func TestEventIsSignedAndDelivered(t *testing.T) {
	f := setup(t, http.StatusOK)
	f.svc.StatusChanged(ctx, change("completed", f.now))
	f.svc.Deliver(ctx)

	require.Len(t, f.rc.got, 1)
	assert.Equal(t, 1, f.rc.verified, "the partner can verify the signature")
	env := f.rc.got[0]
	assert.Equal(t, EventCompleted, env.Type)
	assert.True(t, strings.HasPrefix(env.ID, "evt_"))
	assert.Equal(t, "tx-31", env.Data.TransactionID)
	assert.Equal(t, "anchor-tx-31", env.Data.PayoutReference)
	assert.Equal(t, "156320.00", env.Data.AmountOut.Amount)
	assert.Equal(t, "2.3", env.Data.Fee.Amount)
	assert.Equal(t, DeliveryDelivered, f.store.M[env.ID].Status)
	assert.Len(t, f.store.Attempts, 1)
}

func TestOneEventPerChange(t *testing.T) {
	f := setup(t, http.StatusOK)
	c := change("completed", f.now)
	f.svc.StatusChanged(ctx, c)
	f.svc.StatusChanged(ctx, c)
	assert.Len(t, f.store.M, 1, "the same change never becomes two events")

	f.svc.StatusChanged(ctx, change("on_hold", f.now.Add(time.Second)))
	assert.Len(t, f.store.M, 2)
}

func TestOnlyPartnerStatusesAndSEP31(t *testing.T) {
	f := setup(t, http.StatusOK)
	f.svc.StatusChanged(ctx, change("pending_sender", f.now))
	assert.Empty(t, f.store.M, "pending_sender is not a partner event")

	f.svc.platform = &platform{tx: &sap.Transaction{ID: "tx-24", Sep: "24", Kind: "withdrawal", Creator: &sap.StellarID{Account: "GPARTNER"}}}
	f.svc.StatusChanged(ctx, tracker.Change{TransactionID: "tx-24", To: "completed", At: f.now})
	assert.Empty(t, f.store.M, "withdrawals do not go to partners")
}

func TestRetriesOnScheduleThenAlerts(t *testing.T) {
	f := setup(t, http.StatusInternalServerError)
	start := f.now
	f.svc.StatusChanged(ctx, change("completed", start))

	var waits []time.Duration
	last := start
	for i := 0; i < 10 && len(f.al.got) == 0; i++ {
		f.svc.Deliver(ctx)
		for _, d := range f.store.M {
			if d.Status == DeliveryPending {
				waits = append(waits, d.NextAt.Sub(last))
				last = d.NextAt
				f.now = d.NextAt
			}
		}
	}
	assert.Equal(t, Backoff, waits, "1m, 5m, 30m, 2h, 6h")
	require.Len(t, f.al.got, 1, "one alert after the last attempt")
	assert.Contains(t, f.al.got[0], "webhook delivery failed")
	for _, d := range f.store.M {
		assert.Equal(t, DeliveryFailed, d.Status)
		assert.Equal(t, len(Backoff)+1, d.Attempts)
	}
	assert.Len(t, f.store.Attempts, len(Backoff)+1, "every attempt is logged")

	f.rc.status = http.StatusOK
	for id := range f.store.M {
		require.NoError(t, f.svc.Redeliver(ctx, id))
	}
	f.svc.Deliver(ctx)
	for _, d := range f.store.M {
		assert.Equal(t, DeliveryDelivered, d.Status, "a failed event can be redelivered by hand")
	}
}

func TestSafeClientRefusesInternalAddresses(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()
	_, err := SafeClient().Get(srv.URL)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "refusing")
}

func TestRegisterNeedsHTTPS(t *testing.T) {
	box, _ := secure.NewBox(make([]byte, 32))
	p := NewPartners(NewMemPartners(), box, audit.Nop{})
	for _, u := range []string{"http://partner.example/hook", "ftp://x", "https://user:pw@partner.example/", "not a url"} {
		_, _, err := p.Register(ctx, "GPARTNER", u)
		var uerr *UserError
		assert.ErrorAs(t, err, &uerr, u)
	}
	pt, secret, err := p.Register(ctx, "GPARTNER", "https://partner.example/hook")
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(secret, "whsec_"))
	assert.NotContains(t, string(pt.Sealed), secret, "the secret is stored encrypted")
	got, err := p.Secret(ctx, pt.ID)
	require.NoError(t, err)
	assert.Equal(t, secret, got)
}

const sep10Secret = "sep10-jwt-secret-sep10-jwt-secret-xx"

func sep10Token(t *testing.T, sub string, exp time.Time) string {
	t.Helper()
	s, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.RegisteredClaims{Subject: sub, ExpiresAt: jwt.NewNumericDate(exp)}).SignedString([]byte(sep10Secret))
	require.NoError(t, err)
	return s
}

func TestSelfServeRegistration(t *testing.T) {
	box, _ := secure.NewBox(make([]byte, 32))
	p := NewPartners(NewMemPartners(), box, audit.Nop{})
	h := RegisterHandler(p, sep10Secret)
	call := func(token, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/partner/webhook", bytes.NewBufferString(body))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		h(w, req)
		return w
	}

	assert.Equal(t, http.StatusUnauthorized, call("", `{"url":"https://p.example/h"}`).Code)
	assert.Equal(t, http.StatusUnauthorized, call(sep10Token(t, "GPARTNER", time.Now().Add(-time.Minute)), `{"url":"https://p.example/h"}`).Code)
	assert.Equal(t, http.StatusUnauthorized, call(sep10Token(t, "GPARTNER:123", time.Now().Add(time.Hour)), `{"url":"https://p.example/h"}`).Code)

	w := call(sep10Token(t, "GPARTNER", time.Now().Add(time.Hour)), `{"url":"https://p.example/h"}`)
	require.Equal(t, http.StatusOK, w.Code)
	var out map[string]string
	require.NoError(t, json.NewDecoder(w.Body).Decode(&out))
	assert.Equal(t, "GPARTNER", out["account"])
	assert.True(t, strings.HasPrefix(out["secret"], "whsec_"))
	assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
}
