package config

import (
	"encoding/base64"
	"fmt"
	"math/big"
	"os"
	"strings"
	"time"

	"github.com/stellar/go-stellar-sdk/strkey"
)

const (
	Testnet = "testnet"
	Mainnet = "mainnet"

	TestnetPassphrase = "Test SDF Network ; September 2015"
	TestnetHorizonURL = "https://horizon-testnet.stellar.org"
	TestnetUSDCIssuer = "GBBD47IF6LWK7P7MDEVSCWR7DPUWV3NY3DTQEVFL4NAT4AQH3ZLLFLA5"

	MainnetPassphrase = "Public Global Stellar Network ; September 2015"
	MainnetHorizonURL = "https://horizon.stellar.org"
	MainnetUSDCIssuer = "GA5ZSEJYB37JRC5AVCIA5MOP4RHTM335X2KGX3IHOJAPP5RE34K4KZVN"

	DojahURL        = "https://api.dojah.io"
	DojahSandboxURL = "https://sandbox.dojah.io"

	// KYC_VERIFIER values. Mainnet must use Dojah.
	KYCTestnet = "testnet"
	KYCDojah   = "dojah"

	minSharedSecretLen = 32
)

type Config struct {
	Port    string
	Network string

	NetworkPassphrase   string
	HorizonURL          string
	USDCIssuer          string
	SigningKey          string
	DistributionAccount string

	HomeDomain    string
	WebAuthDomain string

	PlatformURL          string
	PlatformAPISecret    string
	CallbackAPISecret    string
	InteractiveJWTSecret string
	Sep6MoreInfoSecret   string
	Sep24MoreInfoSecret  string

	DatabaseURL   string
	DatabaseName  string
	EncryptionKey []byte

	KYCVerifier    string
	DojahBaseURL   string
	DojahAppID     string
	DojahSecretKey string
	// DojahLogExchanges logs each Dojah call with identity values masked.
	// Testnet only.
	DojahLogExchanges bool

	CoreAPIURL    string
	CoreAPISecret string

	NGNPerUSDC *big.Rat
	NGNPerXLM  *big.Rat

	PollInterval      time.Duration
	ReconcileInterval time.Duration
	AlertWebhookURL   string

	// Tranche 2 capabilities. Each is off unless its flag is set to true.
	SEP38Enabled      bool
	SEP31Enabled      bool
	CheckoutEnabled   bool
	WebhooksEnabled   bool
	RefundsEnabled    bool
	SEP10GuardEnabled bool

	QuoteTTL                 time.Duration
	QuoteMaxRateAge          time.Duration
	QuoteAllowConfiguredRate bool
	FeePercent               *big.Rat
	FeeFixedUSD              *big.Rat

	// UnmatchedGrace is how long reconciliation waits before calling a payment
	// with an unknown memo unmatched.
	UnmatchedGrace time.Duration
	// StatusInterval is how often the status tracker polls SAP.
	StatusInterval time.Duration
	// StuckAfter is how long a transaction may sit in one status before an alert.
	StuckAfter time.Duration

	// CheckoutOrderKey is core's Ed25519 public key for checkout order tokens,
	// as a Stellar public key (G...).
	CheckoutOrderKey string
	// MerchantAPISecret authenticates core's merchant payee calls.
	MerchantAPISecret string
	// CheckoutLimitNGN and CheckoutDailyLimitNGN cap one checkout and one
	// merchant's checkouts per day, in naira.
	CheckoutLimitNGN      *big.Rat
	CheckoutDailyLimitNGN *big.Rat
	// CheckoutMerchantPaysFee is decision D11: the merchant receives the order
	// amount less the fee unless CHECKOUT_FEE_PAYER is shopper.
	CheckoutMerchantPaysFee bool

	// MonitoringEnabled runs the status tracker, the repeated KYC and observer
	// alerts and the monitoring API. Webhooks and SEP-31 also start the tracker.
	MonitoringEnabled  bool
	PayoutCheckEnabled bool
	// AdminAPISecret authenticates core's admin calls (refund review and
	// monitoring). Each token names the admin.
	AdminAPISecret string
	// SEP10JWTSecret is SAP's SEP-10 JWT secret, used to authenticate partners
	// registering their webhook.
	SEP10JWTSecret string
	// SEPServerURL is SAP's SEP server, where the SEP-10 guard forwards.
	SEPServerURL      string
	ObserverHealthURL string
	ObserverSilence   time.Duration
}

// Load reads the Business Server configuration from the environment.
// STELLAR_NETWORK is testnet (the default) or mainnet. Dojah settings are
// required on mainnet, and on testnet only when KYC_VERIFIER=dojah.
func Load() (*Config, error) {
	var missing []string
	req := func(key string) string {
		v := strings.TrimSpace(os.Getenv(key))
		if v == "" {
			missing = append(missing, key)
		}
		return v
	}

	network := strings.ToLower(getEnv("STELLAR_NETWORK", Testnet))
	passphrase, horizon, usdc := TestnetPassphrase, TestnetHorizonURL, TestnetUSDCIssuer
	switch network {
	case Testnet:
	case Mainnet:
		passphrase, horizon, usdc = MainnetPassphrase, MainnetHorizonURL, MainnetUSDCIssuer
	default:
		return nil, fmt.Errorf("STELLAR_NETWORK must be testnet or mainnet, got %q", network)
	}

	cfg := &Config{
		Port:                 getEnv("PORT", "8081"),
		Network:              network,
		NetworkPassphrase:    passphrase,
		HorizonURL:           getEnv("HORIZON_URL", horizon),
		USDCIssuer:           getEnv("USDC_ISSUER", usdc),
		SigningKey:           req("SEP10_SIGNING_KEY"),
		DistributionAccount:  req("DISTRIBUTION_ACCOUNT"),
		HomeDomain:           req("HOME_DOMAIN"),
		WebAuthDomain:        req("WEB_AUTH_DOMAIN"),
		PlatformURL:          strings.TrimRight(req("PLATFORM_API_URL"), "/"),
		PlatformAPISecret:    req("PLATFORM_API_SECRET"),
		CallbackAPISecret:    req("CALLBACK_API_SECRET"),
		InteractiveJWTSecret: req("SEP24_INTERACTIVE_JWT_SECRET"),
		Sep6MoreInfoSecret:   strings.TrimSpace(os.Getenv("SEP6_MORE_INFO_JWT_SECRET")),
		Sep24MoreInfoSecret:  strings.TrimSpace(os.Getenv("SEP24_MORE_INFO_JWT_SECRET")),
		DatabaseURL:          req("DATABASE_URL"),
		DatabaseName:         getEnv("DATABASE_NAME", "stellar_anchor"),
		DojahAppID:           strings.TrimSpace(os.Getenv("DOJAH_APP_ID")),
		DojahSecretKey:       strings.TrimSpace(os.Getenv("DOJAH_SECRET_KEY")),
		CoreAPIURL:           strings.TrimRight(req("CORE_API_URL"), "/"),
		CoreAPISecret:        req("CORE_API_SECRET"),
		AlertWebhookURL:      strings.TrimSpace(os.Getenv("ALERT_WEBHOOK_URL")),
	}
	verifier, dojahURL := KYCTestnet, DojahSandboxURL
	if network == Mainnet {
		verifier, dojahURL = KYCDojah, DojahURL
	}
	cfg.KYCVerifier = strings.ToLower(getEnv("KYC_VERIFIER", verifier))
	switch {
	case cfg.KYCVerifier != KYCTestnet && cfg.KYCVerifier != KYCDojah:
		return nil, fmt.Errorf("KYC_VERIFIER must be testnet or dojah, got %q", cfg.KYCVerifier)
	case network == Mainnet && cfg.KYCVerifier != KYCDojah:
		return nil, fmt.Errorf("KYC_VERIFIER must be dojah on mainnet")
	}
	cfg.DojahBaseURL = strings.TrimRight(getEnv("DOJAH_BASE_URL", dojahURL), "/")
	if cfg.KYCVerifier == KYCDojah {
		req("DOJAH_APP_ID")
		req("DOJAH_SECRET_KEY")
	}
	encKey := req("DATA_ENCRYPTION_KEY")
	usdcRate := req("NGN_PER_USDC")
	xlmRate := req("NGN_PER_XLM")

	if len(missing) > 0 {
		return nil, fmt.Errorf("missing required env vars: %s", strings.Join(missing, ", "))
	}

	for _, kv := range [][2]string{
		{"SEP10_SIGNING_KEY", cfg.SigningKey},
		{"DISTRIBUTION_ACCOUNT", cfg.DistributionAccount},
		{"USDC_ISSUER", cfg.USDCIssuer},
	} {
		if !strkey.IsValidEd25519PublicKey(kv[1]) {
			return nil, fmt.Errorf("%s must be a Stellar public key (G...)", kv[0])
		}
	}

	for _, kv := range [][2]string{
		{"PLATFORM_API_SECRET", cfg.PlatformAPISecret},
		{"CALLBACK_API_SECRET", cfg.CallbackAPISecret},
		{"SEP24_INTERACTIVE_JWT_SECRET", cfg.InteractiveJWTSecret},
		{"CORE_API_SECRET", cfg.CoreAPISecret},
	} {
		if len(kv[1]) < minSharedSecretLen {
			return nil, fmt.Errorf("%s must be at least %d characters", kv[0], minSharedSecretLen)
		}
	}
	// The more info secrets are optional so the server still starts before
	// they are set; the status page then turns every link away.
	for _, kv := range [][2]string{
		{"SEP6_MORE_INFO_JWT_SECRET", cfg.Sep6MoreInfoSecret},
		{"SEP24_MORE_INFO_JWT_SECRET", cfg.Sep24MoreInfoSecret},
	} {
		if kv[1] != "" && len(kv[1]) < minSharedSecretLen {
			return nil, fmt.Errorf("%s must be at least %d characters", kv[0], minSharedSecretLen)
		}
	}

	key, err := base64.StdEncoding.DecodeString(encKey)
	if err != nil || len(key) != 32 {
		return nil, fmt.Errorf("DATA_ENCRYPTION_KEY must be 32 bytes, base64 encoded")
	}
	cfg.EncryptionKey = key

	if cfg.NGNPerUSDC, err = positiveRate("NGN_PER_USDC", usdcRate); err != nil {
		return nil, err
	}
	if cfg.NGNPerXLM, err = positiveRate("NGN_PER_XLM", xlmRate); err != nil {
		return nil, err
	}
	if cfg.PollInterval, err = duration("POLL_INTERVAL", "15s"); err != nil {
		return nil, err
	}
	if cfg.ReconcileInterval, err = duration("RECONCILE_INTERVAL", "10m"); err != nil {
		return nil, err
	}
	if err := loadTranche2(cfg); err != nil {
		return nil, err
	}

	return cfg, nil
}

func loadTranche2(cfg *Config) error {
	var err error
	flags := []struct {
		key string
		dst *bool
	}{
		{"SEP38_ENABLED", &cfg.SEP38Enabled},
		{"SEP31_ENABLED", &cfg.SEP31Enabled},
		{"CHECKOUT_ENABLED", &cfg.CheckoutEnabled},
		{"WEBHOOKS_ENABLED", &cfg.WebhooksEnabled},
		{"REFUNDS_ENABLED", &cfg.RefundsEnabled},
		{"SEP10_GUARD_ENABLED", &cfg.SEP10GuardEnabled},
		{"QUOTE_ALLOW_CONFIGURED_RATE", &cfg.QuoteAllowConfiguredRate},
		{"MONITORING_ENABLED", &cfg.MonitoringEnabled},
		{"PAYOUT_CHECK_ENABLED", &cfg.PayoutCheckEnabled},
		{"DOJAH_LOG_EXCHANGES", &cfg.DojahLogExchanges},
	}
	for _, f := range flags {
		if *f.dst, err = flag(f.key); err != nil {
			return err
		}
	}
	if cfg.QuoteAllowConfiguredRate && cfg.Network == Mainnet {
		return fmt.Errorf("QUOTE_ALLOW_CONFIGURED_RATE is for testnet only")
	}
	if cfg.DojahLogExchanges && cfg.Network == Mainnet {
		return fmt.Errorf("DOJAH_LOG_EXCHANGES is for testnet only")
	}
	for _, d := range []struct {
		key, fallback string
		dst           *time.Duration
	}{
		{"QUOTE_TTL", "5m", &cfg.QuoteTTL},
		{"QUOTE_MAX_RATE_AGE", "15m", &cfg.QuoteMaxRateAge},
		{"UNMATCHED_GRACE", "10m", &cfg.UnmatchedGrace},
		{"STATUS_INTERVAL", "15s", &cfg.StatusInterval},
		{"STUCK_AFTER", "30m", &cfg.StuckAfter},
		{"OBSERVER_SILENCE", "5m", &cfg.ObserverSilence},
	} {
		if *d.dst, err = duration(d.key, d.fallback); err != nil {
			return err
		}
	}
	for _, r := range []struct {
		key, fallback string
		dst           **big.Rat
	}{
		{"FEE_PERCENT", "0", &cfg.FeePercent},
		{"FEE_FIXED_USD", "0", &cfg.FeeFixedUSD},
		{"CHECKOUT_LIMIT_NGN", "500000", &cfg.CheckoutLimitNGN},
		{"CHECKOUT_DAILY_LIMIT_NGN", "2000000", &cfg.CheckoutDailyLimitNGN},
	} {
		v, ok := new(big.Rat).SetString(getEnv(r.key, r.fallback))
		if !ok || v.Sign() < 0 {
			return fmt.Errorf("%s must be a number, zero or more", r.key)
		}
		*r.dst = v
	}
	if cfg.FeePercent.Cmp(big.NewRat(1, 2)) >= 0 {
		return fmt.Errorf("FEE_PERCENT is a fraction below 0.5, such as 0.02 for 2%%")
	}

	cfg.CheckoutOrderKey = strings.TrimSpace(os.Getenv("CHECKOUT_ORDER_PUBLIC_KEY"))
	cfg.MerchantAPISecret = strings.TrimSpace(os.Getenv("MERCHANT_API_SECRET"))
	if cfg.CheckoutEnabled {
		if !strkey.IsValidEd25519PublicKey(cfg.CheckoutOrderKey) {
			return fmt.Errorf("CHECKOUT_ENABLED needs CHECKOUT_ORDER_PUBLIC_KEY, a Stellar public key (G...)")
		}
		if len(cfg.MerchantAPISecret) < minSharedSecretLen {
			return fmt.Errorf("CHECKOUT_ENABLED needs MERCHANT_API_SECRET of at least %d characters", minSharedSecretLen)
		}
		if cfg.MerchantAPISecret == cfg.CoreAPISecret || cfg.MerchantAPISecret == cfg.CallbackAPISecret {
			return fmt.Errorf("MERCHANT_API_SECRET must not reuse another secret")
		}
	}
	if cfg.CheckoutEnabled && !cfg.SEP38Enabled {
		return fmt.Errorf("CHECKOUT_ENABLED needs SEP38_ENABLED, since checkout quotes a fixed naira amount")
	}
	if cfg.SEP31Enabled && !cfg.SEP38Enabled {
		return fmt.Errorf("SEP31_ENABLED needs SEP38_ENABLED, since every SEP-31 payment is priced with a firm quote")
	}
	switch strings.ToLower(getEnv("CHECKOUT_FEE_PAYER", "merchant")) {
	case "merchant":
		cfg.CheckoutMerchantPaysFee = true
	case "shopper":
	default:
		return fmt.Errorf("CHECKOUT_FEE_PAYER must be merchant or shopper")
	}

	cfg.AdminAPISecret = strings.TrimSpace(os.Getenv("ADMIN_API_SECRET"))
	if cfg.RefundsEnabled && cfg.AdminAPISecret == "" {
		return fmt.Errorf("REFUNDS_ENABLED needs ADMIN_API_SECRET")
	}
	cfg.SEP10JWTSecret = strings.TrimSpace(os.Getenv("SEP10_JWT_SECRET"))
	if cfg.WebhooksEnabled && cfg.SEP10JWTSecret == "" {
		return fmt.Errorf("WEBHOOKS_ENABLED needs SEP10_JWT_SECRET, SAP's SEP-10 JWT secret")
	}
	for _, sec := range []struct{ key, v string }{{"ADMIN_API_SECRET", cfg.AdminAPISecret}, {"SEP10_JWT_SECRET", cfg.SEP10JWTSecret}} {
		if sec.v == "" {
			continue
		}
		if len(sec.v) < minSharedSecretLen {
			return fmt.Errorf("%s must be at least %d characters", sec.key, minSharedSecretLen)
		}
		for _, other := range []string{cfg.CoreAPISecret, cfg.CallbackAPISecret, cfg.PlatformAPISecret, cfg.MerchantAPISecret, cfg.InteractiveJWTSecret} {
			if sec.v == other {
				return fmt.Errorf("%s must not reuse another secret", sec.key)
			}
		}
	}
	if cfg.AdminAPISecret != "" && cfg.AdminAPISecret == cfg.SEP10JWTSecret {
		return fmt.Errorf("ADMIN_API_SECRET must not reuse another secret")
	}

	cfg.SEPServerURL = strings.TrimRight(getEnv("SEP_SERVER_URL", "http://platform:8080"), "/")
	cfg.ObserverHealthURL = strings.TrimSpace(os.Getenv("OBSERVER_HEALTH_URL"))
	return nil
}

func flag(key string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(key))) {
	case "", "false", "0", "no":
		return false, nil
	case "true", "1", "yes":
		return true, nil
	}
	return false, fmt.Errorf("%s must be true or false", key)
}

func getEnv(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func positiveRate(key, v string) (*big.Rat, error) {
	r, ok := new(big.Rat).SetString(v)
	if !ok || r.Sign() <= 0 {
		return nil, fmt.Errorf("%s must be a positive number", key)
	}
	return r, nil
}

func duration(key, fallback string) (time.Duration, error) {
	d, err := time.ParseDuration(getEnv(key, fallback))
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("%s must be a positive duration such as 15s or 10m", key)
	}
	return d, nil
}
