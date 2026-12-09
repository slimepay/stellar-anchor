package checkout

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The same vector is pinned in core's pkg/anchorclient, so a change to the
// token format on either side fails a test.
const (
	vectorPublicKey = "GB43KVROR7TFJ6KAPCYRF2FJROTZAH4FHLTJLPWX4DRZCC5NASLGITR6"
	vectorToken     = "eyJ2IjoxLCJtZXJjaGFudF9pZCI6Im1fMTIzIiwibWVyY2hhbnRfbmFtZSI6IkFkYSBTdG9yZXMiLCJvcmRlcl9pZCI6Im9yZF80NTYiLCJhbW91bnRfbmduIjoiMTUwMDAuMDAiLCJhc3NldCI6IlVTREMiLCJuZXR3b3JrIjoidGVzdG5ldCIsImV4cCI6MTc5OTY2MTYwMH0.l4nwScjVeJjt6xiPnM2vR3AuIdEOTWebNS-pXq3ds1lBExozodwF7H_XicwJVgS0SCcUBNeo8Lxeiuxm2Sv6Cw"
)

func TestCoreOrderVector(t *testing.T) {
	v, err := NewVerifier(vectorPublicKey, "testnet")
	require.NoError(t, err)
	v.now = func() time.Time { return time.Unix(1799661600-60, 0) }
	c, err := v.Verify(vectorToken)
	require.NoError(t, err)
	assert.Equal(t, Claims{Version: 1, MerchantID: "m_123", MerchantName: "Ada Stores", OrderID: "ord_456",
		AmountNGN: "15000.00", Asset: "USDC", Network: "testnet", Expires: 1799661600}, *c)

	v.now = func() time.Time { return time.Unix(1799661600, 0) }
	_, err = v.Verify(vectorToken)
	assert.ErrorIs(t, err, ErrTokenExpired)
}
