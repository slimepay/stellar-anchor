package config

import (
	"encoding/base64"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func validEnv(t *testing.T) {
	t.Helper()
	secret := strings.Repeat("s", 32)
	for k, v := range map[string]string{
		"SEP10_SIGNING_KEY":            "GDQERENWDDSQZS7R7WKHZI3BSOYMV3FSWR7TFUYFTKQ447PIX6NREOJM",
		"DISTRIBUTION_ACCOUNT":         "GBN4NNCDGJO4XW4KQU3CBIESUJWFVBUZPOKUZHT7W7WRB7CWOA7BXVQF",
		"HOME_DOMAIN":                  "slimepay.com",
		"WEB_AUTH_DOMAIN":              "anchor.slimepay.com",
		"PLATFORM_API_URL":             "http://platform:8085/",
		"PLATFORM_API_SECRET":          secret,
		"CALLBACK_API_SECRET":          secret,
		"SEP24_INTERACTIVE_JWT_SECRET": secret,
		"DATABASE_URL":                 "mongodb://localhost:27017",
		"DATA_ENCRYPTION_KEY":          base64.StdEncoding.EncodeToString(make([]byte, 32)),
		"DOJAH_APP_ID":                 "app",
		"DOJAH_SECRET_KEY":             "key",
		"CORE_API_URL":                 "https://core.example.com",
		"CORE_API_SECRET":              secret,
		"NGN_PER_USDC":                 "1500",
		"NGN_PER_XLM":                  "250.5",
		"STELLAR_NETWORK":              "",
		"USDC_ISSUER":                  "",
		"DOJAH_BASE_URL":               "",
		"POLL_INTERVAL":                "",
		"SEP6_MORE_INFO_JWT_SECRET":    "",
		"SEP24_MORE_INFO_JWT_SECRET":   "",
	} {
		t.Setenv(k, v)
	}
}

func TestLoad(t *testing.T) {
	validEnv(t)
	cfg, err := Load()
	require.NoError(t, err)
	assert.Equal(t, TestnetPassphrase, cfg.NetworkPassphrase)
	assert.Equal(t, TestnetUSDCIssuer, cfg.USDCIssuer)
	assert.Equal(t, Testnet, cfg.Network)
	assert.Equal(t, KYCTestnet, cfg.KYCVerifier)
	assert.Equal(t, DojahSandboxURL, cfg.DojahBaseURL, "testnet never defaults to production Dojah")
	assert.Equal(t, "http://platform:8085", cfg.PlatformURL)
	assert.Equal(t, "250.50", cfg.NGNPerXLM.FloatString(2))
	assert.Equal(t, "15s", cfg.PollInterval.String())
}

func TestLoadMainnet(t *testing.T) {
	validEnv(t)
	t.Setenv("STELLAR_NETWORK", "mainnet")
	cfg, err := Load()
	require.NoError(t, err)
	assert.Equal(t, Mainnet, cfg.Network)
	assert.Equal(t, MainnetPassphrase, cfg.NetworkPassphrase)
	assert.Equal(t, MainnetHorizonURL, cfg.HorizonURL)
	assert.Equal(t, MainnetUSDCIssuer, cfg.USDCIssuer)
	assert.Equal(t, KYCDojah, cfg.KYCVerifier)
	assert.Equal(t, DojahURL, cfg.DojahBaseURL)

	t.Setenv("KYC_VERIFIER", "testnet")
	_, err = Load()
	assert.ErrorContains(t, err, "KYC_VERIFIER must be dojah on mainnet")
	t.Setenv("KYC_VERIFIER", "")

	t.Setenv("DOJAH_LOG_EXCHANGES", "true")
	_, err = Load()
	assert.ErrorContains(t, err, "DOJAH_LOG_EXCHANGES is for testnet only")
	t.Setenv("DOJAH_LOG_EXCHANGES", "")

	t.Setenv("DOJAH_APP_ID", "")
	_, err = Load()
	assert.ErrorContains(t, err, "DOJAH_APP_ID", "Dojah is required on mainnet")
}

func TestLoadTestnetWithoutDojah(t *testing.T) {
	validEnv(t)
	t.Setenv("DOJAH_APP_ID", "")
	t.Setenv("DOJAH_SECRET_KEY", "")
	_, err := Load()
	assert.NoError(t, err)
}

func TestLoadTestnetDojahSandbox(t *testing.T) {
	validEnv(t)
	t.Setenv("KYC_VERIFIER", "dojah")
	cfg, err := Load()
	require.NoError(t, err)
	assert.Equal(t, KYCDojah, cfg.KYCVerifier)
	assert.Equal(t, DojahSandboxURL, cfg.DojahBaseURL)

	t.Setenv("DOJAH_SECRET_KEY", "")
	_, err = Load()
	assert.ErrorContains(t, err, "DOJAH_SECRET_KEY", "the sandbox needs credentials too")

	t.Setenv("KYC_VERIFIER", "maybe")
	_, err = Load()
	assert.ErrorContains(t, err, "KYC_VERIFIER must be testnet or dojah")
}

func TestLoadMoreInfoSecrets(t *testing.T) {
	validEnv(t)
	cfg, err := Load()
	require.NoError(t, err, "the more info secrets are optional")
	assert.Empty(t, cfg.Sep6MoreInfoSecret)
	assert.Empty(t, cfg.Sep24MoreInfoSecret)

	t.Setenv("SEP6_MORE_INFO_JWT_SECRET", strings.Repeat("6", 32))
	t.Setenv("SEP24_MORE_INFO_JWT_SECRET", strings.Repeat("4", 32))
	cfg, err = Load()
	require.NoError(t, err)
	assert.Equal(t, strings.Repeat("6", 32), cfg.Sep6MoreInfoSecret)
	assert.Equal(t, strings.Repeat("4", 32), cfg.Sep24MoreInfoSecret)
}

func TestLoadRejectsUnknownNetwork(t *testing.T) {
	validEnv(t)
	t.Setenv("STELLAR_NETWORK", "futurenet")
	_, err := Load()
	assert.ErrorContains(t, err, "STELLAR_NETWORK")
}

func TestLoadRejectsBadValues(t *testing.T) {
	cases := map[string]string{
		"SEP10_SIGNING_KEY":          "SBADSECRETINSTEADOFPUBLICKEY",
		"PLATFORM_API_SECRET":        "short",
		"DATA_ENCRYPTION_KEY":        base64.StdEncoding.EncodeToString(make([]byte, 16)),
		"NGN_PER_USDC":               "-1",
		"POLL_INTERVAL":              "soon",
		"SEP6_MORE_INFO_JWT_SECRET":  "short",
		"SEP24_MORE_INFO_JWT_SECRET": "short",
	}
	for key, value := range cases {
		t.Run(key, func(t *testing.T) {
			validEnv(t)
			t.Setenv(key, value)
			_, err := Load()
			assert.ErrorContains(t, err, key)
		})
	}
}

func TestLoadListsMissing(t *testing.T) {
	validEnv(t)
	t.Setenv("DATABASE_URL", "")
	t.Setenv("CORE_API_SECRET", "")
	_, err := Load()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "DATABASE_URL")
	assert.Contains(t, err.Error(), "CORE_API_SECRET")
}

func TestTranche2OffByDefault(t *testing.T) {
	validEnv(t)
	cfg, err := Load()
	require.NoError(t, err)
	assert.False(t, cfg.SEP38Enabled)
	assert.False(t, cfg.SEP31Enabled)
	assert.False(t, cfg.CheckoutEnabled)
	assert.False(t, cfg.WebhooksEnabled)
	assert.False(t, cfg.RefundsEnabled)
	assert.False(t, cfg.SEP10GuardEnabled)
	assert.False(t, cfg.QuoteAllowConfiguredRate)
	assert.Equal(t, "5m0s", cfg.QuoteTTL.String())
	assert.Equal(t, "15m0s", cfg.QuoteMaxRateAge.String())
	assert.Equal(t, "10m0s", cfg.UnmatchedGrace.String())
	assert.Equal(t, 0, cfg.FeePercent.Sign())
	assert.False(t, cfg.MonitoringEnabled)
	assert.False(t, cfg.PayoutCheckEnabled)
	assert.True(t, cfg.CheckoutMerchantPaysFee)
	assert.Equal(t, "http://platform:8080", cfg.SEPServerURL)
	assert.Empty(t, cfg.AdminAPISecret)
}

func TestTranche2Secrets(t *testing.T) {
	validEnv(t)
	t.Setenv("REFUNDS_ENABLED", "true")
	t.Setenv("WEBHOOKS_ENABLED", "true")
	t.Setenv("ADMIN_API_SECRET", strings.Repeat("a", 32))
	t.Setenv("SEP10_JWT_SECRET", strings.Repeat("j", 32))
	t.Setenv("CHECKOUT_FEE_PAYER", "shopper")
	cfg, err := Load()
	require.NoError(t, err)
	assert.Equal(t, strings.Repeat("a", 32), cfg.AdminAPISecret)
	assert.False(t, cfg.CheckoutMerchantPaysFee)
}

func TestTranche2Settings(t *testing.T) {
	validEnv(t)
	t.Setenv("SEP38_ENABLED", "true")
	t.Setenv("FEE_PERCENT", "0.02")
	t.Setenv("FEE_FIXED_USD", "0.30")
	t.Setenv("QUOTE_ALLOW_CONFIGURED_RATE", "true")
	cfg, err := Load()
	require.NoError(t, err)
	assert.True(t, cfg.SEP38Enabled)
	assert.True(t, cfg.QuoteAllowConfiguredRate)
	assert.Equal(t, "0.02", cfg.FeePercent.FloatString(2))
	assert.Equal(t, "0.30", cfg.FeeFixedUSD.FloatString(2))
}

func TestTranche2Rejects(t *testing.T) {
	cases := map[string]map[string]string{
		"bad flag":                       {"SEP38_ENABLED": "maybe"},
		"configured rate on mainnet":     {"STELLAR_NETWORK": "mainnet", "QUOTE_ALLOW_CONFIGURED_RATE": "true"},
		"fee percent as a whole":         {"FEE_PERCENT": "2"},
		"checkout without SEP-38":        {"CHECKOUT_ENABLED": "true", "CHECKOUT_ORDER_PUBLIC_KEY": "GDQERENWDDSQZS7R7WKHZI3BSOYMV3FSWR7TFUYFTKQ447PIX6NREOJM", "MERCHANT_API_SECRET": strings.Repeat("m", 32)},
		"checkout without order key":     {"SEP38_ENABLED": "true", "CHECKOUT_ENABLED": "true", "MERCHANT_API_SECRET": strings.Repeat("m", 32)},
		"refunds without admin secret":   {"REFUNDS_ENABLED": "true"},
		"webhooks without SEP-10 secret": {"WEBHOOKS_ENABLED": "true"},
		"short admin secret":             {"ADMIN_API_SECRET": "short"},
		"admin reusing a secret":         {"ADMIN_API_SECRET": strings.Repeat("s", 32)},
		"admin equal to SEP-10 secret":   {"ADMIN_API_SECRET": strings.Repeat("x", 32), "SEP10_JWT_SECRET": strings.Repeat("x", 32)},
		"SEP-31 without SEP-38":          {"SEP31_ENABLED": "true"},
		"unknown fee payer":              {"CHECKOUT_FEE_PAYER": "nobody"},
		"checkout reusing a secret":      {"SEP38_ENABLED": "true", "CHECKOUT_ENABLED": "true", "CHECKOUT_ORDER_PUBLIC_KEY": "GDQERENWDDSQZS7R7WKHZI3BSOYMV3FSWR7TFUYFTKQ447PIX6NREOJM", "MERCHANT_API_SECRET": strings.Repeat("s", 32)},
	}
	for name, env := range cases {
		t.Run(name, func(t *testing.T) {
			validEnv(t)
			for k, v := range env {
				t.Setenv(k, v)
			}
			_, err := Load()
			assert.Error(t, err)
		})
	}
}
