// Package checkout ties a merchant checkout to the SEP-24 withdrawal that pays
// it. Core signs each order; the Business Server checks the signature, binds
// the order to one transaction once, and pays the merchant's verified payee.
package checkout

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"aidmedium/stellar-anchor/internal/money"

	"github.com/stellar/go-stellar-sdk/strkey"
)

// Claims is what core signs for one order.
type Claims struct {
	Version      int    `json:"v"`
	MerchantID   string `json:"merchant_id"`
	MerchantName string `json:"merchant_name"`
	OrderID      string `json:"order_id"`
	AmountNGN    string `json:"amount_ngn"`
	// Asset is the Stellar asset code the shopper pays in: USDC or XLM.
	Asset   string `json:"asset"`
	Network string `json:"network"`
	Expires int64  `json:"exp"`
}

var (
	ErrBadToken     = errors.New("the checkout link is not valid")
	ErrTokenExpired = errors.New("the checkout link has expired, start again from the merchant's page")
)

// Verifier checks order tokens signed by core's Ed25519 key.
type Verifier struct {
	key     ed25519.PublicKey
	network string
	now     func() time.Time
}

// NewVerifier takes core's public key as a Stellar address (G...).
func NewVerifier(publicKey, network string) (*Verifier, error) {
	raw, err := strkey.Decode(strkey.VersionByteAccountID, publicKey)
	if err != nil {
		return nil, fmt.Errorf("checkout order key: %w", err)
	}
	return &Verifier{key: ed25519.PublicKey(raw), network: network, now: time.Now}, nil
}

// Verify checks a token of the form base64url(claims) "." base64url(signature)
// and returns its claims.
func (v *Verifier) Verify(token string) (*Claims, error) {
	payload, sig, ok := strings.Cut(token, ".")
	if !ok {
		return nil, ErrBadToken
	}
	body, err1 := base64.RawURLEncoding.DecodeString(payload)
	signature, err2 := base64.RawURLEncoding.DecodeString(sig)
	if err1 != nil || err2 != nil || len(signature) != ed25519.SignatureSize {
		return nil, ErrBadToken
	}
	if !ed25519.Verify(v.key, []byte(payload), signature) {
		return nil, ErrBadToken
	}
	var c Claims
	if err := json.Unmarshal(body, &c); err != nil {
		return nil, ErrBadToken
	}
	if err := c.valid(v.network); err != nil {
		return nil, err
	}
	if !v.now().Before(time.Unix(c.Expires, 0)) {
		return nil, ErrTokenExpired
	}
	return &c, nil
}

func (c *Claims) valid(network string) error {
	amount, err := money.Parse(c.AmountNGN)
	switch {
	case c.Version != 1, c.MerchantID == "", c.OrderID == "", c.Expires == 0:
		return ErrBadToken
	case c.Network != network:
		return ErrBadToken
	case c.Asset != "USDC" && c.Asset != "XLM":
		return ErrBadToken
	case err != nil || amount.Sign() <= 0 || money.Decimals(c.AmountNGN) > 2:
		return ErrBadToken
	}
	return nil
}

// Sign makes a token for claims with core's private key. Core has its own
// signer; this one is for tests and the reference client.
func Sign(priv ed25519.PrivateKey, c Claims) (string, error) {
	body, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	payload := base64.RawURLEncoding.EncodeToString(body)
	return payload + "." + base64.RawURLEncoding.EncodeToString(ed25519.Sign(priv, []byte(payload))), nil
}

func amount(c *Claims) *big.Rat {
	r, _ := money.Parse(c.AmountNGN)
	return r
}
