// Package quote prices SEP-38 quotes for the Business Server: the GET /rate
// callback SAP makes, and the quotes the SEP-24 page asks the user to accept.
package quote

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"time"

	"aidmedium/stellar-anchor/internal/money"
	"aidmedium/stellar-anchor/internal/payout"

	"github.com/rs/zerolog/log"
)

const (
	AssetNGN = "iso4217:NGN"
	AssetXLM = "stellar:native"

	SourceCoinGeckoUSDT = "coingecko_usdt"
	SourceCoinGeckoUSD  = "coingecko_usd"
	SourceAdmin         = "admin"
	SourceConfigured    = "configured"
)

// ErrNoRate means no rate fresh enough to quote on is available. It is shown
// to the wallet as is.
var ErrNoRate = errors.New("no fresh exchange rate is available right now, try again shortly")

// Rate is the naira price of one unit of an asset, and where it came from.
type Rate struct {
	NGNPerUnit *big.Rat
	Source     string
	FetchedAt  time.Time
}

// CoreRates is core's live rate feed.
type CoreRates interface {
	UsdtNgnRate(ctx context.Context) (*payout.Rate, error)
}

// Rates picks the rate for each asset. USDC follows core's live feed and XLM
// the configured rate, since core has no XLM feed.
type Rates struct {
	Core           CoreRates
	USDCAsset      string
	ConfiguredUSDC *big.Rat
	ConfiguredXLM  *big.Rat
	// AllowConfiguredUSDC lets USDC fall back to ConfiguredUSDC when the live
	// rate is refused. It is meant for testnet only.
	AllowConfiguredUSDC bool
	MaxAge              time.Duration
	Now                 func() time.Time
}

// Supported reports whether asset can be quoted against naira.
func (r *Rates) Supported(asset string) bool {
	return asset == AssetXLM || asset == r.USDCAsset
}

func (r *Rates) Rate(ctx context.Context, asset string) (Rate, error) {
	switch asset {
	case AssetXLM:
		return Rate{NGNPerUnit: r.ConfiguredXLM, Source: SourceConfigured, FetchedAt: r.now()}, nil
	case r.USDCAsset:
		live, err := r.live(ctx)
		if err == nil {
			return live, nil
		}
		if r.AllowConfiguredUSDC {
			log.Warn().Err(err).Msg("live USDC rate refused, quoting on the configured rate")
			return Rate{NGNPerUnit: r.ConfiguredUSDC, Source: SourceConfigured, FetchedAt: r.now()}, nil
		}
		log.Warn().Err(err).Msg("live USDC rate refused, not quoting")
		return Rate{}, ErrNoRate
	}
	return Rate{}, fmt.Errorf("asset %s is not supported", asset)
}

// live reads core's rate and refuses a zero, admin-set or stale one.
func (r *Rates) live(ctx context.Context) (Rate, error) {
	if r.Core == nil {
		return Rate{}, errors.New("no live rate feed configured")
	}
	res, err := r.Core.UsdtNgnRate(ctx)
	if err != nil {
		return Rate{}, err
	}
	price, err := money.Parse(res.Rate)
	if err != nil || price.Sign() <= 0 {
		return Rate{}, fmt.Errorf("core returned rate %q", res.Rate)
	}
	switch res.Source {
	case SourceCoinGeckoUSDT, SourceCoinGeckoUSD:
	case SourceAdmin:
		return Rate{}, errors.New("core is on its admin-set fallback rate")
	default:
		return Rate{}, fmt.Errorf("core returned unknown rate source %q", res.Source)
	}
	if res.FetchedAt.IsZero() || r.now().Sub(res.FetchedAt) > r.MaxAge {
		return Rate{}, fmt.Errorf("core rate fetched at %s is older than %s", res.FetchedAt.Format(time.RFC3339), r.MaxAge)
	}
	return Rate{NGNPerUnit: price, Source: res.Source, FetchedAt: res.FetchedAt.UTC()}, nil
}

func (r *Rates) now() time.Time {
	if r.Now != nil {
		return r.Now().UTC()
	}
	return time.Now().UTC()
}
