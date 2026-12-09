package sep10guard

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stellar/go-stellar-sdk/keypair"
	"github.com/stellar/go-stellar-sdk/network"
	"github.com/stellar/go-stellar-sdk/txnbuild"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func challenge(t *testing.T, server, client *keypair.Full) *txnbuild.Transaction {
	t.Helper()
	tx, err := txnbuild.BuildChallengeTx(server.Seed(), client.Address(), "anchor.example", "anchor.example",
		network.TestNetworkPassphrase, 15*time.Minute, nil)
	require.NoError(t, err)
	return tx
}

func setup(t *testing.T, upstreamStatus *atomic.Int32) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	sap := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(int(upstreamStatus.Load()))
		_, _ = w.Write([]byte(`{"token":"t"}`))
	}))
	t.Cleanup(sap.Close)
	u, _ := url.Parse(sap.URL)
	g := New(NewMemStore(), network.TestNetworkPassphrase, u)
	srv := httptest.NewServer(g)
	t.Cleanup(srv.Close)
	return srv, &calls
}

func post(t *testing.T, srv *httptest.Server, contentType, body string) int {
	t.Helper()
	resp, err := http.Post(srv.URL+"/auth", contentType, strings.NewReader(body))
	require.NoError(t, err)
	resp.Body.Close()
	return resp.StatusCode
}

func TestSameChallengeRefusedTwice(t *testing.T) {
	var status atomic.Int32
	status.Store(200)
	srv, calls := setup(t, &status)
	server, client := keypair.MustRandom(), keypair.MustRandom()
	tx := challenge(t, server, client)
	signed, err := tx.Sign(network.TestNetworkPassphrase, client)
	require.NoError(t, err)
	xdr, _ := signed.Base64()

	assert.Equal(t, 200, post(t, srv, "application/json", `{"transaction":"`+xdr+`"}`))
	assert.Equal(t, 400, post(t, srv, "application/json", `{"transaction":"`+xdr+`"}`))
	assert.Equal(t, 400, post(t, srv, "application/x-www-form-urlencoded", "transaction="+url.QueryEscape(xdr)),
		"the form body is the same challenge")

	other := keypair.MustRandom()
	resigned, err := tx.Sign(network.TestNetworkPassphrase, other)
	require.NoError(t, err)
	rx, _ := resigned.Base64()
	assert.Equal(t, 400, post(t, srv, "application/json", `{"transaction":"`+rx+`"}`),
		"extra signatures do not make a new challenge")
	assert.Equal(t, int32(1), calls.Load())

	fresh, _ := challenge(t, server, client).Sign(network.TestNetworkPassphrase, client)
	fx, _ := fresh.Base64()
	assert.Equal(t, 200, post(t, srv, "application/json", `{"transaction":"`+fx+`"}`))
}

func TestRefusedBySAPCanBeRetried(t *testing.T) {
	var status atomic.Int32
	status.Store(400)
	srv, calls := setup(t, &status)
	server, client := keypair.MustRandom(), keypair.MustRandom()
	tx, _ := challenge(t, server, client).Sign(network.TestNetworkPassphrase, client)
	xdr, _ := tx.Base64()
	body := `{"transaction":"` + xdr + `"}`

	assert.Equal(t, 400, post(t, srv, "application/json", body))
	status.Store(200)
	assert.Equal(t, 200, post(t, srv, "application/json", body))
	assert.Equal(t, 400, post(t, srv, "application/json", body))
	assert.Equal(t, int32(2), calls.Load())
}

func TestUnreadableAndGetPassThrough(t *testing.T) {
	var status atomic.Int32
	status.Store(200)
	srv, calls := setup(t, &status)
	assert.Equal(t, 200, post(t, srv, "application/json", `{"transaction":"not xdr"}`))
	assert.Equal(t, 200, post(t, srv, "application/json", `{"transaction":"not xdr"}`))
	resp, err := http.Get(srv.URL + "/auth?account=GABC")
	require.NoError(t, err)
	resp.Body.Close()
	assert.Equal(t, int32(3), calls.Load())
}

func TestMemStoreExpiry(t *testing.T) {
	s := NewMemStore()
	now := time.Now()
	s.now = func() time.Time { return now }
	require.NoError(t, s.Reserve(t.Context(), "h", now.Add(time.Minute)))
	assert.ErrorIs(t, s.Reserve(t.Context(), "h", now.Add(time.Minute)), ErrUsed)
	now = now.Add(2 * time.Minute)
	assert.NoError(t, s.Reserve(t.Context(), "h", now.Add(time.Minute)))
}
