package refund

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"aidmedium/stellar-anchor/internal/audit"
	"aidmedium/stellar-anchor/internal/auth"
	"aidmedium/stellar-anchor/internal/chain"
	"aidmedium/stellar-anchor/internal/sap"

	"github.com/go-chi/chi"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	dist  = "GDIST"
	payer = "GPAYER"
	hashA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	hashR = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	usdc  = "stellar:USDC:GISSUER"
)

type memoSet map[string]bool

func (m memoSet) KnowsMemo(_ context.Context, memo string) (bool, error) { return m[memo], nil }

type fakeChain map[string]*chain.Transaction

func (f fakeChain) Transaction(_ context.Context, h string) (*chain.Transaction, error) {
	if tx, ok := f[h]; ok {
		return tx, nil
	}
	return nil, chain.ErrNotFound
}

func (f fakeChain) IncomingPayments(context.Context, string, string, int) ([]chain.Payment, string, error) {
	return nil, "", nil
}

type alerts struct{ n int }

func (a *alerts) Alert(context.Context, string, string) { a.n++ }

type recorder struct{ actions []string }

func (r *recorder) Record(_ context.Context, e audit.Entry) { r.actions = append(r.actions, e.Action) }

func setup(t *testing.T) (*Service, memoSet, fakeChain, *recorder) {
	t.Helper()
	memos, ch, rec := memoSet{}, fakeChain{}, &recorder{}
	s := NewService(NewMemStore(), memos, ch, dist, &alerts{}, rec)
	require.NoError(t, s.Unmatched(context.Background(), chain.Payment{TxHash: hashA, From: payer, To: dist,
		Asset: usdc, Amount: "10.0000000", Memo: "12345"}, "no transaction has memo 12345"))
	return s, memos, ch, rec
}

func refundTx(memo string) *chain.Transaction {
	return &chain.Transaction{Hash: hashR, Successful: true, Memo: memo,
		Payments: []chain.Payment{{From: dist, To: payer, Asset: usdc, Amount: "10"}}}
}

func TestTwoAdminsRefund(t *testing.T) {
	ctx := context.Background()
	s, _, ch, rec := setup(t)

	_, err := s.Mark(ctx, hashA, "alice")
	require.NoError(t, err)
	in, err := s.Approve(ctx, hashA, "bob")
	require.NoError(t, err)
	assert.Equal(t, Instruction{TxHash: hashA, From: dist, To: payer, Asset: usdc, Amount: "10.0000000",
		Memo: "refund:aaaaaaaaaaaaaaaaaaaa"}, *in)
	assert.LessOrEqual(t, len(in.Memo), 28)

	_, err = s.Approve(ctx, hashA, "carol")
	assert.ErrorIs(t, err, ErrState, "a payment is approved once")
	again, err := s.Instruction(ctx, hashA)
	require.NoError(t, err, "an approved refund can be read again to retry the send")
	assert.Equal(t, *in, *again)

	ch[hashR] = refundTx(in.Memo)
	p, err := s.Sent(ctx, hashA, hashR, "bob")
	require.NoError(t, err)
	assert.Equal(t, StatusRefunded, p.Status)
	assert.Equal(t, []string{"refund.marked", "refund.approved", "refund.sent"}, rec.actions)

	handled, err := s.Handled(ctx, hashA)
	require.NoError(t, err)
	assert.True(t, handled, "a refunded payment is not reported again")

	repeat, err := s.Sent(ctx, hashA, hashR, "bob")
	require.NoError(t, err, "reporting the same refund twice is fine")
	assert.Equal(t, hashR, repeat.RefundTxHash)
	_, err = s.Instruction(ctx, hashA)
	assert.ErrorIs(t, err, ErrState, "a refunded payment gives no instruction")
}

func TestSameAdminRefused(t *testing.T) {
	ctx := context.Background()
	s, _, _, _ := setup(t)
	_, err := s.Mark(ctx, hashA, "alice")
	require.NoError(t, err)
	_, err = s.Approve(ctx, hashA, "alice")
	assert.ErrorIs(t, err, ErrSameAdmin)
	_, err = s.Approve(ctx, hashA, "")
	assert.ErrorIs(t, err, ErrNoAdmin)
}

func TestApproveNeedsMark(t *testing.T) {
	s, _, _, _ := setup(t)
	_, err := s.Approve(context.Background(), hashA, "bob")
	assert.ErrorIs(t, err, ErrState)
}

func TestMemoFoundAtApprovalCancels(t *testing.T) {
	ctx := context.Background()
	s, memos, _, rec := setup(t)
	_, err := s.Mark(ctx, hashA, "alice")
	require.NoError(t, err)
	memos["12345"] = true

	_, err = s.Approve(ctx, hashA, "bob")
	assert.ErrorIs(t, err, ErrNowMatched)
	p, _ := s.store.Get(ctx, hashA)
	assert.Equal(t, StatusMatched, p.Status)
	assert.Contains(t, rec.actions, "refund.cancelled_matched")
	handled, _ := s.Handled(ctx, hashA)
	assert.True(t, handled)
}

func TestSentChecksTheLedger(t *testing.T) {
	ctx := context.Background()
	cases := map[string]*chain.Transaction{
		"failed":       {Hash: hashR, Successful: false, Memo: Memo(hashA), Payments: refundTx("").Payments},
		"wrong memo":   refundTx("refund:other"),
		"wrong payee":  {Hash: hashR, Successful: true, Memo: Memo(hashA), Payments: []chain.Payment{{From: dist, To: "GOTHER", Asset: usdc, Amount: "10"}}},
		"short amount": {Hash: hashR, Successful: true, Memo: Memo(hashA), Payments: []chain.Payment{{From: dist, To: payer, Asset: usdc, Amount: "9"}}},
		"wrong asset":  {Hash: hashR, Successful: true, Memo: Memo(hashA), Payments: []chain.Payment{{From: dist, To: payer, Asset: "stellar:native", Amount: "10"}}},
	}
	for name, tx := range cases {
		t.Run(name, func(t *testing.T) {
			s, _, ch, _ := setup(t)
			_, _ = s.Mark(ctx, hashA, "alice")
			_, err := s.Approve(ctx, hashA, "bob")
			require.NoError(t, err)
			ch[hashR] = tx
			_, err = s.Sent(ctx, hashA, hashR, "bob")
			assert.ErrorIs(t, err, ErrBadRefund)
			p, _ := s.store.Get(ctx, hashA)
			assert.Equal(t, StatusApproved, p.Status)
		})
	}
}

func TestOneRefundTxForOnePayment(t *testing.T) {
	ctx := context.Background()
	st := NewMemStore()
	require.NoError(t, st.Insert(ctx, &Payment{TxHash: "x", Status: StatusApproved}))
	require.NoError(t, st.Insert(ctx, &Payment{TxHash: "y", Status: StatusApproved, RefundTxHash: hashR}))
	_, err := st.Transition(ctx, &Payment{TxHash: "x", Status: StatusRefunded, RefundTxHash: hashR}, StatusApproved)
	assert.ErrorIs(t, err, ErrBadRefund)
}

func TestUnmatchedIdempotent(t *testing.T) {
	ctx := context.Background()
	s, _, _, _ := setup(t)
	require.NoError(t, s.Unmatched(ctx, chain.Payment{TxHash: hashA}, "again"))
	all, err := s.List(ctx, nil)
	require.NoError(t, err)
	require.Len(t, all, 1)
	assert.Equal(t, "10.0000000", all[0].Amount)
	handled, _ := s.Handled(ctx, hashA)
	assert.False(t, handled, "an open payment is still reported")
}

type lister map[string][]sap.Transaction

func (l lister) ListTransactions(_ context.Context, sep string, _ []string, page, _ int) ([]sap.Transaction, error) {
	if page > 0 {
		return nil, nil
	}
	return l[sep], nil
}

func TestSAPScan(t *testing.T) {
	ctx := context.Background()
	scan := SAPScan{Platform: lister{"6": {{Memo: "777"}}}, Seps: []string{"24", "6"}}
	known, err := scan.KnowsMemo(ctx, "777")
	require.NoError(t, err)
	assert.True(t, known)
	known, _ = AnyMemos{memoSet{}, scan}.KnowsMemo(ctx, "888")
	assert.False(t, known)

	sep31 := SAPScan{Platform: lister{"31": {{Memo: "999"}}}, Seps: []string{"24", "6", "31"}}
	known, err = sep31.KnowsMemo(ctx, "999")
	require.NoError(t, err)
	assert.True(t, known, "an open SEP-31 transaction with the memo cancels the refund")
}

func adminToken(t *testing.T, secret, sub, aud string) string {
	t.Helper()
	tok, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.RegisteredClaims{Subject: sub,
		Audience: jwt.ClaimStrings{aud}, ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Minute))}).SignedString([]byte(secret))
	require.NoError(t, err)
	return tok
}

func TestHandlerUsesTokenAdmin(t *testing.T) {
	const secret = "admin-secret-admin-secret-admin-secret"
	s, _, _, _ := setup(t)
	r := chi.NewRouter()
	r.Group(func(r chi.Router) {
		r.Use(auth.RequireAdminAuth(secret))
		NewHandler(s).Routes(r)
	})
	call := func(path, tok string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader("{}"))
		req.Header.Set("Authorization", "Bearer "+tok)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}

	assert.Equal(t, http.StatusForbidden, call("/admin/refunds/"+hashA+"/mark", adminToken(t, secret, "alice", auth.AudMerchantAPI)).Code)
	assert.Equal(t, http.StatusForbidden, call("/admin/refunds/"+hashA+"/mark", adminToken(t, secret, "", auth.AudAdminAPI)).Code)
	assert.Equal(t, http.StatusOK, call("/admin/refunds/"+hashA+"/mark", adminToken(t, secret, "alice", auth.AudAdminAPI)).Code)
	assert.Equal(t, http.StatusConflict, call("/admin/refunds/"+hashA+"/approve", adminToken(t, secret, "alice", auth.AudAdminAPI)).Code)
	w := call("/admin/refunds/"+hashA+"/approve", adminToken(t, secret, "bob", auth.AudAdminAPI))
	assert.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), `"memo":"refund:aaaaaaaaaaaaaaaaaaaa"`)
	assert.Equal(t, http.StatusBadRequest, call("/admin/refunds/nothex/mark", adminToken(t, secret, "bob", auth.AudAdminAPI)).Code)
	assert.Equal(t, http.StatusBadRequest, call("/admin/refunds/"+hashA+"/sent", adminToken(t, secret, "bob", auth.AudAdminAPI)).Code)
}
