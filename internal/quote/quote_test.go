package quote

import (
	"context"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"aidmedium/stellar-anchor/internal/auth"
	"aidmedium/stellar-anchor/internal/money"
	"aidmedium/stellar-anchor/internal/payout"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const usdc = "stellar:USDC:GBBD47IF6LWK7P7MDEVSCWR7DPUWV3NY3DTQEVFL4NAT4AQH3ZLLFLA5"

var (
	ctx = context.Background()
	t0  = time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
)

type fakeCore struct {
	rate *payout.Rate
	err  error
}

func (f *fakeCore) UsdtNgnRate(context.Context) (*payout.Rate, error) {
	if f.err != nil {
		return nil, f.err
	}
	cp := *f.rate
	return &cp, nil
}

func liveCore(rate string) *fakeCore {
	return &fakeCore{rate: &payout.Rate{Rate: rate, Source: SourceCoinGeckoUSDT, FetchedAt: t0.Add(-2 * time.Minute)}}
}

func newSvc(core *fakeCore, fee Fee, allowConfigured bool) (*Service, *MemStore) {
	rates := &Rates{
		Core: core, USDCAsset: usdc,
		ConfiguredUSDC: big.NewRat(1500, 1), ConfiguredXLM: big.NewRat(250, 1),
		AllowConfiguredUSDC: allowConfigured, MaxAge: 15 * time.Minute,
		Now: func() time.Time { return t0 },
	}
	store := NewMemStore()
	svc := NewService(rates, fee, store, 5*time.Minute)
	svc.now = func() time.Time { return t0 }
	return svc, store
}

func productionFee() Fee {
	return Fee{Percent: big.NewRat(2, 100), FixedUSD: big.NewRat(3, 10)}
}

func TestIndicativeSellAmountNoFee(t *testing.T) {
	svc, store := newSvc(liveCore("1600"), Fee{}, false)
	q, err := svc.Price(ctx, Request{Type: TypeIndicative, SellAsset: usdc, BuyAsset: AssetNGN, SellAmount: "10"})
	require.NoError(t, err)

	assert.Equal(t, "10.0000000", q.SellAmount)
	assert.Equal(t, "16000.00", q.BuyAmount)
	assert.Equal(t, "0.0000000", q.FeeTotal)
	assert.Empty(t, q.FeeDetails)
	assert.Equal(t, SourceCoinGeckoUSDT, q.RateSource)
	assert.Empty(t, q.ID, "indicative prices have no id")
	assert.True(t, q.ExpiresAt.IsZero())
	assert.Empty(t, store.M, "indicative prices are not stored")
}

func TestFirmSellAmountWithProductionFee(t *testing.T) {
	svc, store := newSvc(liveCore("1600"), productionFee(), false)
	q, err := svc.Price(ctx, Request{Type: TypeFirm, SellAsset: usdc, BuyAsset: AssetNGN, SellAmount: "100", ClientID: "GCLIENT"})
	require.NoError(t, err)

	// 2% of 100 is 2 USDC; $0.30 is NGN 480, which is 0.3 USDC at 1600.
	assert.Equal(t, "2.3000000", q.FeeTotal)
	assert.Equal(t, usdc, q.FeeAsset)
	require.Len(t, q.FeeDetails, 2)
	assert.Equal(t, "2.0000000", q.FeeDetails[0].Amount)
	assert.Equal(t, "0.3000000", q.FeeDetails[1].Amount)
	assert.Equal(t, "156320.00", q.BuyAmount, "97.7 USDC at 1600")
	assert.Equal(t, t0.Add(5*time.Minute), q.ExpiresAt)
	assert.NotEmpty(t, q.ID)
	assert.Equal(t, "GCLIENT", q.ClientID)
	stored, ok := store.M[q.ID]
	require.True(t, ok, "firm quotes are stored")
	assert.Equal(t, q.BuyAmount, stored.BuyAmount)
	assertConsistent(t, q)
}

func TestFirmBuyAmountPaysAtLeastTheBuyAmount(t *testing.T) {
	svc, _ := newSvc(liveCore("1537.25"), productionFee(), false)
	q, err := svc.Price(ctx, Request{Type: TypeFirm, SellAsset: usdc, BuyAsset: AssetNGN, BuyAmount: "25000"})
	require.NoError(t, err)

	assert.Equal(t, "25000.00", q.BuyAmount)
	sell, _ := money.Parse(q.SellAmount)
	fee, _ := money.Parse(q.FeeTotal)
	net := new(big.Rat).Sub(sell, fee)
	paid := new(big.Rat).Mul(net, big.NewRat(153725, 100))
	assert.GreaterOrEqual(t, paid.Cmp(big.NewRat(25000, 1)), 0, "what is left after the fee buys the full naira amount")
	pct := new(big.Rat).Mul(sell, big.NewRat(2, 100))
	feeLeft := new(big.Rat).Sub(fee, pct)
	assert.GreaterOrEqual(t, feeLeft.Sign(), 0, "the fee covers 2% of the sell amount")
	assertConsistent(t, q)
}

func TestXLMQuoteUsesConfiguredRateAndUSDCForTheFixedFee(t *testing.T) {
	svc, _ := newSvc(liveCore("1600"), productionFee(), false)
	q, err := svc.Price(ctx, Request{Type: TypeFirm, SellAsset: AssetXLM, BuyAsset: AssetNGN, SellAmount: "100"})
	require.NoError(t, err)

	assert.Equal(t, SourceConfigured, q.RateSource)
	// $0.30 is NGN 480 at the USDC rate, which is 1.92 XLM at 250.
	require.Len(t, q.FeeDetails, 2)
	assert.Equal(t, "1.9200000", q.FeeDetails[1].Amount)
	assert.Equal(t, "3.9200000", q.FeeTotal)
	assert.Equal(t, "24020.00", q.BuyAmount)
	assertConsistent(t, q)
}

func TestRefusesBadLiveRates(t *testing.T) {
	cases := map[string]*fakeCore{
		"zero rate":      {rate: &payout.Rate{Rate: "0", Source: SourceCoinGeckoUSDT, FetchedAt: t0}},
		"admin source":   {rate: &payout.Rate{Rate: "1600", Source: SourceAdmin, FetchedAt: t0}},
		"unknown source": {rate: &payout.Rate{Rate: "1600", Source: "guess", FetchedAt: t0}},
		"stale":          {rate: &payout.Rate{Rate: "1600", Source: SourceCoinGeckoUSD, FetchedAt: t0.Add(-16 * time.Minute)}},
		"no fetch time":  {rate: &payout.Rate{Rate: "1600", Source: SourceCoinGeckoUSD}},
		"core down":      {err: errors.New("connection refused")},
	}
	for name, core := range cases {
		t.Run(name, func(t *testing.T) {
			svc, store := newSvc(core, Fee{}, false)
			for _, typ := range []string{TypeIndicative, TypeFirm} {
				_, err := svc.Price(ctx, Request{Type: typ, SellAsset: usdc, BuyAsset: AssetNGN, SellAmount: "10"})
				assert.ErrorIs(t, err, ErrNoRate)
			}
			assert.Empty(t, store.M)
		})
	}
}

func TestConfiguredFallbackOnlyWhenAllowed(t *testing.T) {
	core := &fakeCore{rate: &payout.Rate{Rate: "1600", Source: SourceAdmin, FetchedAt: t0}}
	svc, _ := newSvc(core, Fee{}, true)
	q, err := svc.Price(ctx, Request{Type: TypeFirm, SellAsset: usdc, BuyAsset: AssetNGN, SellAmount: "10"})
	require.NoError(t, err)
	assert.Equal(t, SourceConfigured, q.RateSource)
	assert.Equal(t, "15000.00", q.BuyAmount)
}

func TestRefusesBadRequests(t *testing.T) {
	cases := map[string]Request{
		"bad type":           {Type: "indicative_price", SellAsset: usdc, BuyAsset: AssetNGN, SellAmount: "10"},
		"unsupported sell":   {Type: TypeFirm, SellAsset: "stellar:EURC:GISSUER", BuyAsset: AssetNGN, SellAmount: "10"},
		"reverse pair":       {Type: TypeFirm, SellAsset: AssetNGN, BuyAsset: usdc, SellAmount: "10"},
		"both amounts":       {Type: TypeFirm, SellAsset: usdc, BuyAsset: AssetNGN, SellAmount: "10", BuyAmount: "100"},
		"no amount":          {Type: TypeFirm, SellAsset: usdc, BuyAsset: AssetNGN},
		"too many decimals":  {Type: TypeFirm, SellAsset: usdc, BuyAsset: AssetNGN, SellAmount: "1.12345678"},
		"naira decimals":     {Type: TypeFirm, SellAsset: usdc, BuyAsset: AssetNGN, BuyAmount: "100.123"},
		"negative":           {Type: TypeFirm, SellAsset: usdc, BuyAsset: AssetNGN, SellAmount: "-1"},
		"below minimum":      {Type: TypeFirm, SellAsset: usdc, BuyAsset: AssetNGN, SellAmount: "0.01"},
		"expire_after later": {Type: TypeFirm, SellAsset: usdc, BuyAsset: AssetNGN, SellAmount: "10", ExpireAfter: t0.Add(time.Hour)},
	}
	for name, req := range cases {
		t.Run(name, func(t *testing.T) {
			svc, store := newSvc(liveCore("1600"), Fee{}, false)
			_, err := svc.Price(ctx, req)
			var uerr *UserError
			assert.ErrorAs(t, err, &uerr)
			assert.Empty(t, store.M)
		})
	}
}

func TestFeeLargerThanAmountRefused(t *testing.T) {
	svc, _ := newSvc(liveCore("1600"), productionFee(), false)
	_, err := svc.Price(ctx, Request{Type: TypeFirm, SellAsset: usdc, BuyAsset: AssetNGN, SellAmount: "0.2"})
	var uerr *UserError
	assert.ErrorAs(t, err, &uerr)
}

func TestUseBindsOnceAndRefusesExpired(t *testing.T) {
	svc, _ := newSvc(liveCore("1600"), Fee{}, false)
	q, err := svc.Price(ctx, Request{Type: TypeFirm, SellAsset: usdc, BuyAsset: AssetNGN, SellAmount: "10"})
	require.NoError(t, err)

	_, err = svc.Use(ctx, q.ID, "tx-1")
	require.NoError(t, err)
	_, err = svc.Use(ctx, q.ID, "tx-1")
	assert.NoError(t, err, "binding again to the same transaction is fine")
	_, err = svc.Use(ctx, q.ID, "tx-2")
	assert.ErrorIs(t, err, ErrUsed)

	q2, err := svc.Price(ctx, Request{Type: TypeFirm, SellAsset: usdc, BuyAsset: AssetNGN, SellAmount: "10"})
	require.NoError(t, err)
	svc.now = func() time.Time { return t0.Add(5 * time.Minute) }
	_, err = svc.Use(ctx, q2.ID, "tx-3")
	assert.ErrorIs(t, err, ErrExpired)
}

// assertConsistent checks the rule SAP applies to a rate whose fee is in the
// sell asset: sell_amount = price * buy_amount + fee.
func assertConsistent(t *testing.T, q *Quote) {
	t.Helper()
	sell, _ := money.Parse(q.SellAmount)
	buy, _ := money.Parse(q.BuyAmount)
	price, _ := money.Parse(q.Price)
	fee, _ := money.Parse(q.FeeTotal)
	got := new(big.Rat).Add(new(big.Rat).Mul(price, buy), fee)
	diff := new(big.Rat).Abs(new(big.Rat).Sub(got, sell))
	assert.LessOrEqual(t, diff.Cmp(big.NewRat(1, 10000000)), 0, "sell %s vs price*buy+fee %s", q.SellAmount, got.FloatString(9))

	var detailSum big.Rat
	for _, d := range q.FeeDetails {
		a, _ := money.Parse(d.Amount)
		detailSum.Add(&detailSum, a)
	}
	if len(q.FeeDetails) > 0 {
		assert.Equal(t, 0, detailSum.Cmp(fee), "fee.total is the sum of its details")
	}
}

const callbackSecret = "callback-secret-callback-secret-callback"

func callbackToken(t *testing.T) string {
	t.Helper()
	claims := jwt.RegisteredClaims{
		Audience:  jwt.ClaimStrings{auth.AudCallbackAPI},
		ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Minute)),
	}
	s, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(callbackSecret))
	require.NoError(t, err)
	return s
}

func rateServer(t *testing.T, svc *Service) *httptest.Server {
	srv := httptest.NewServer(auth.RequireCallbackAuth(callbackSecret)(RateHandler(svc)))
	t.Cleanup(srv.Close)
	return srv
}

func getRate(t *testing.T, srv *httptest.Server, token string, params url.Values) (int, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/rate?"+params.Encode(), nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	var body map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&body)
	return resp.StatusCode, body
}

func TestRateCallback(t *testing.T) {
	svc, _ := newSvc(liveCore("1600"), productionFee(), false)
	srv := rateServer(t, svc)
	token := callbackToken(t)

	status, body := getRate(t, srv, token, url.Values{"type": {"firm"}, "sell_asset": {usdc}, "buy_asset": {AssetNGN}, "sell_amount": {"100"}, "client_id": {"GCLIENT"}})
	require.Equal(t, http.StatusOK, status)
	rate := body["rate"].(map[string]any)
	assert.NotEmpty(t, rate["id"])
	assert.Equal(t, "2026-12-21T09:05:00Z", rate["expires_at"])
	assert.Equal(t, "100.0000000", rate["sell_amount"])
	assert.Equal(t, "156320.00", rate["buy_amount"])
	fee := rate["fee"].(map[string]any)
	assert.Equal(t, "2.3000000", fee["total"])
	assert.Equal(t, usdc, fee["asset"])
	assert.Len(t, fee["details"], 2)

	status, body = getRate(t, srv, token, url.Values{"type": {"indicative"}, "sell_asset": {usdc}, "buy_asset": {AssetNGN}, "buy_amount": {"50000"}})
	require.Equal(t, http.StatusOK, status)
	rate = body["rate"].(map[string]any)
	assert.Nil(t, rate["id"])
	assert.Nil(t, rate["expires_at"])
	assert.Equal(t, "50000.00", rate["buy_amount"])
}

func TestRateCallbackErrors(t *testing.T) {
	svc, _ := newSvc(liveCore("1600"), Fee{}, false)
	srv := rateServer(t, svc)

	status, _ := getRate(t, srv, "", url.Values{"type": {"firm"}, "sell_asset": {usdc}, "buy_asset": {AssetNGN}, "sell_amount": {"10"}})
	assert.Equal(t, http.StatusForbidden, status, "no token")
	status, _ = getRate(t, srv, "not-a-token", url.Values{"type": {"firm"}, "sell_asset": {usdc}, "buy_asset": {AssetNGN}, "sell_amount": {"10"}})
	assert.Equal(t, http.StatusForbidden, status, "bad token")

	token := callbackToken(t)
	status, body := getRate(t, srv, token, url.Values{"type": {"firm"}, "sell_asset": {"stellar:EURC:GX"}, "buy_asset": {AssetNGN}, "sell_amount": {"10"}})
	assert.Equal(t, http.StatusUnprocessableEntity, status)
	assert.NotEmpty(t, body["error"])
	status, _ = getRate(t, srv, token, url.Values{"type": {"firm"}, "sell_asset": {usdc}, "buy_asset": {AssetNGN}, "sell_amount": {"10"}, "expire_after": {"tomorrow"}})
	assert.Equal(t, http.StatusUnprocessableEntity, status)

	stale, _ := newSvc(&fakeCore{rate: &payout.Rate{Rate: "1600", Source: SourceAdmin, FetchedAt: t0}}, Fee{}, false)
	status, body = getRate(t, rateServer(t, stale), token, url.Values{"type": {"firm"}, "sell_asset": {usdc}, "buy_asset": {AssetNGN}, "sell_amount": {"10"}})
	assert.Equal(t, http.StatusUnprocessableEntity, status)
	assert.Equal(t, ErrNoRate.Error(), body["error"])
}

func TestGrossBuyAmountTakesTheFeeFromWhatIsReceived(t *testing.T) {
	svc, _ := newSvc(liveCore("1600"), productionFee(), false)
	q, err := svc.Price(ctx, Request{Type: TypeFirm, SellAsset: usdc, BuyAsset: AssetNGN, GrossBuyAmount: "16000", Reference: "order:o-1"})
	require.NoError(t, err)

	assert.Equal(t, "10.0000000", q.SellAmount, "the shopper sends the order's value")
	// 2% of 10 is 0.2 USDC and $0.30 is 0.3 USDC: 9.5 USDC reaches the merchant.
	assert.Equal(t, "0.5000000", q.FeeTotal)
	assert.Equal(t, "15200.00", q.BuyAmount)
	assert.Equal(t, "order:o-1", q.Reference)
	assertConsistent(t, q)

	_, err = svc.Price(ctx, Request{Type: TypeFirm, SellAsset: usdc, BuyAsset: AssetNGN, GrossBuyAmount: "16000", SellAmount: "1"})
	assert.Error(t, err, "a gross amount is used alone")
}
