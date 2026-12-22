package customer

import (
	"context"
	"testing"
	"time"

	"aidmedium/stellar-anchor/internal/kyc"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func setupTyped() (*Service, *memStore, *memStore, *fakeVerifier) {
	svc, store, v := setup()
	typed := newMemStore()
	svc.SetTypedStore(typed)
	return svc, store, typed, v
}

func receiverFields() map[string]string {
	f := fullFields()
	delete(f, "email_address")
	return f
}

func TestReceiversNeverOverwriteEachOther(t *testing.T) {
	svc, store, typed, v := setupTyped()
	a, err := svc.Put(ctx, PutRequest{Account: "GPARTNER", Type: TypeSep31Receiver, Fields: receiverFields()})
	require.NoError(t, err)
	other := receiverFields()
	other["first_name"] = "Bola"
	b, err := svc.Put(ctx, PutRequest{Account: "GPARTNER", Type: TypeSep31Receiver, Fields: other})
	require.NoError(t, err)

	assert.NotEqual(t, a.ID, b.ID)
	assert.Len(t, typed.byID, 2)
	assert.Empty(t, store.byID, "SEP-31 customers stay out of the withdrawal store")
	assert.Equal(t, StatusAccepted, a.Status)
	assert.Equal(t, 2, v.calls, "each receiver passes Dojah")
}

func TestReceiverRejectedByDojah(t *testing.T) {
	svc, _, _, v := setupTyped()
	v.decision = kyc.Decision{Status: kyc.StatusRejected, Reason: "no match"}
	resp, err := svc.Put(ctx, PutRequest{Account: "GPARTNER", Type: TypeSep31Receiver, Fields: receiverFields()})
	require.NoError(t, err)
	assert.Equal(t, StatusRejected, resp.Status)
}

func TestSenderNeedsOnlyANameAndNoDojah(t *testing.T) {
	svc, _, _, v := setupTyped()
	resp, err := svc.Put(ctx, PutRequest{Account: "GPARTNER", Type: TypeSep31Sender, Fields: map[string]string{"first_name": "Jane", "last_name": "Doe"}})
	require.NoError(t, err)
	assert.Equal(t, StatusAccepted, resp.Status)
	assert.Equal(t, 0, v.calls)

	got, err := svc.Get(ctx, Query{ID: resp.ID, Account: "GPARTNER", Type: TypeSep31Sender})
	require.NoError(t, err)
	assert.Contains(t, got.ProvidedFields, "first_name")
	assert.NotContains(t, got.Fields, "id_number")
}

func TestTypedGetWithoutIDListsTheTypesFields(t *testing.T) {
	svc, _, _, _ := setupTyped()
	resp, err := svc.Get(ctx, Query{Account: "GPARTNER", Type: TypeSep31Receiver})
	require.NoError(t, err)
	assert.Equal(t, StatusNeedsInfo, resp.Status)
	assert.Contains(t, resp.Fields, "id_number")
	assert.Contains(t, resp.Fields, "bank_account_number")
	assert.True(t, resp.Fields["email_address"].Optional)
}

func TestTypedGetWithoutIDReturnsTheNewestCustomer(t *testing.T) {
	svc, _, _, _ := setupTyped()
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	svc.now = func() time.Time { return now }
	first, err := svc.Put(ctx, PutRequest{Account: "GPARTNER", Type: TypeSep31Receiver, Fields: receiverFields()})
	require.NoError(t, err)
	now = now.Add(time.Second)
	second, err := svc.Put(ctx, PutRequest{Account: "GPARTNER", Type: TypeSep31Receiver, Fields: receiverFields()})
	require.NoError(t, err)
	_, err = svc.Put(ctx, PutRequest{Account: "GPARTNER", Type: TypeSep31Sender, Fields: map[string]string{"first_name": "Jane", "last_name": "Doe"}})
	require.NoError(t, err)

	got, err := svc.Get(ctx, Query{Account: "GPARTNER", Type: TypeSep31Receiver})
	require.NoError(t, err)
	assert.Equal(t, second.ID, got.ID, "SAP's ownership check finds the customer the PUT created")
	assert.NotEqual(t, first.ID, got.ID)

	got, err = svc.Get(ctx, Query{Account: "GPARTNER", Memo: "7", Type: TypeSep31Receiver})
	require.NoError(t, err)
	assert.Empty(t, got.ID, "another memo is another customer")
}

func TestTypedCustomerOfAnotherAccountIsHidden(t *testing.T) {
	svc, _, _, _ := setupTyped()
	resp, err := svc.Put(ctx, PutRequest{Account: "GPARTNER", Type: TypeSep31Receiver, Fields: receiverFields()})
	require.NoError(t, err)
	_, err = svc.Get(ctx, Query{ID: resp.ID, Account: "GOTHER", Type: TypeSep31Receiver})
	assert.ErrorIs(t, err, ErrNotFound)
	_, err = svc.Put(ctx, PutRequest{ID: resp.ID, Account: "GOTHER", Type: TypeSep31Receiver, Fields: receiverFields()})
	assert.ErrorIs(t, err, ErrNotFound)
}

func TestTypedOffWhenNotEnabled(t *testing.T) {
	svc, _, _ := setup()
	_, err := svc.Put(ctx, PutRequest{Account: "GPARTNER", Type: TypeSep31Sender, Fields: map[string]string{"first_name": "J", "last_name": "D"}})
	var verr *ValidationError
	assert.ErrorAs(t, err, &verr)
}

func TestUntypedRequestsUnchanged(t *testing.T) {
	svc, store, typed, _ := setupTyped()
	for _, typ := range []string{"", "sep6", "sep24"} {
		_, err := svc.Put(ctx, PutRequest{Account: "GUSER", Type: typ, Fields: fullFields()})
		require.NoError(t, err)
	}
	assert.Len(t, store.byID, 1, "untyped customers still update one record per account")
	assert.Empty(t, typed.byID)
}

var ctx = context.Background()
