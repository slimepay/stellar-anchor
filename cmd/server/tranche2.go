package main

import (
	"context"
	"errors"
	"net/url"
	"time"

	"aidmedium/stellar-anchor/internal/alert"
	"aidmedium/stellar-anchor/internal/audit"
	"aidmedium/stellar-anchor/internal/auth"
	"aidmedium/stellar-anchor/internal/chain"
	"aidmedium/stellar-anchor/internal/checkout"
	"aidmedium/stellar-anchor/internal/config"
	"aidmedium/stellar-anchor/internal/customer"
	"aidmedium/stellar-anchor/internal/interactive"
	"aidmedium/stellar-anchor/internal/kycwatch"
	"aidmedium/stellar-anchor/internal/observer"
	"aidmedium/stellar-anchor/internal/payout"
	"aidmedium/stellar-anchor/internal/payoutcheck"
	"aidmedium/stellar-anchor/internal/quote"
	"aidmedium/stellar-anchor/internal/refund"
	"aidmedium/stellar-anchor/internal/sap"
	"aidmedium/stellar-anchor/internal/secure"
	"aidmedium/stellar-anchor/internal/sep10guard"
	"aidmedium/stellar-anchor/internal/sep31"
	"aidmedium/stellar-anchor/internal/tracker"
	"aidmedium/stellar-anchor/internal/webhook"
	"aidmedium/stellar-anchor/internal/withdrawal"

	"github.com/go-chi/chi"
	"github.com/rs/zerolog/log"
	"go.mongodb.org/mongo-driver/mongo"
)

// deps is what the Tranche 2 capabilities share with Tranche 1.
type deps struct {
	cfg             *config.Config
	db              *mongo.Database
	box             *secure.Box
	audit           audit.Logger
	alerts          alert.Alerter
	sapClient       *sap.Client
	core            *payout.Client
	horizon         chain.Reader
	customerStore   customer.Store
	customers       *customer.Service
	withdrawalStore withdrawal.Store
}

// tranche2 builds each enabled capability. With every flag off it returns no
// routes and no jobs, and the platform is the plain SAP client.
type tranche2 struct {
	tracker    *tracker.Tracker
	quotes     *quote.Service
	sep31      *sep31.Processor
	sep31DB    sep31.Store
	checkout   *checkout.Service
	orders     checkout.OrderReader
	partners   *webhook.Partners
	webhooks   *webhook.Service
	deliveries webhook.Store
	refunds    *refund.Service
	guard      *sep10guard.Guard
	jobs       []func(ctx context.Context)
	typedCust  customer.Store
}

func mustOK(err error, what string) {
	if err != nil {
		log.Fatal().Err(err).Msg("failed to prepare " + what)
	}
}

// platform is the Platform API client the processors use. With the tracker on
// it records each change the Business Server makes as it makes it.
func (t *tranche2) platform(c *sap.Client) withdrawal.Platform {
	if t.tracker == nil {
		return c
	}
	return tracker.RecordingPlatform{Client: c, T: t.tracker}
}

func buildTranche2(ctx context.Context, d deps) *tranche2 {
	cfg := d.cfg
	t := &tranche2{}
	usdc := "stellar:USDC:" + cfg.USDCIssuer

	if cfg.MonitoringEnabled || cfg.WebhooksEnabled || cfg.SEP31Enabled {
		store, err := tracker.NewMongoStore(ctx, d.db)
		mustOK(err, "tracker store")
		seps := []string{"24", "6"}
		if cfg.SEP31Enabled {
			seps = append(seps, sep31.Sep)
		}
		t.tracker = tracker.New(d.sapClient, store, d.horizon, d.alerts, seps, cfg.StuckAfter)
		t.jobs = append(t.jobs, func(ctx context.Context) { t.tracker.Run(ctx, cfg.StatusInterval) })
	}

	if cfg.SEP38Enabled {
		rates := &quote.Rates{Core: d.core, USDCAsset: usdc, ConfiguredUSDC: cfg.NGNPerUSDC, ConfiguredXLM: cfg.NGNPerXLM,
			AllowConfiguredUSDC: cfg.QuoteAllowConfiguredRate, MaxAge: cfg.QuoteMaxRateAge, Now: time.Now}
		t.quotes = quote.NewService(rates, quote.Fee{Percent: cfg.FeePercent, FixedUSD: cfg.FeeFixedUSD},
			quote.NewMongoStore(d.db), cfg.QuoteTTL)
	}

	if cfg.SEP31Enabled {
		typed, err := customer.NewTypedMongoStore(ctx, d.db, d.box)
		mustOK(err, "SEP-31 customer store")
		t.typedCust = typed
		d.customers.SetTypedStore(typed)
		store, err := sep31.NewMongoStore(ctx, d.db, d.box)
		mustOK(err, "SEP-31 store")
		t.sep31DB = store
		t.sep31 = sep31.NewProcessor(t.platform(d.sapClient), store, d.customers, t.quotes, d.core, d.horizon,
			d.alerts, d.audit, cfg.DistributionAccount, cfg.Network)
		t.jobs = append(t.jobs,
			func(ctx context.Context) { t.sep31.Run(ctx, cfg.PollInterval) },
			func(ctx context.Context) { every(ctx, cfg.ReconcileInterval, t.sep31.ReconcileCompleted) })
	}

	if cfg.CheckoutEnabled {
		v, err := checkout.NewVerifier(cfg.CheckoutOrderKey, cfg.Network)
		mustOK(err, "checkout verifier")
		store, err := checkout.NewMongoStore(ctx, d.db)
		mustOK(err, "checkout store")
		t.orders = store
		t.checkout = checkout.NewService(v, store, d.customers,
			checkout.Limits{PerCheckout: cfg.CheckoutLimitNGN, PerDay: cfg.CheckoutDailyLimitNGN}, usdc, d.audit)
	}

	if cfg.WebhooksEnabled {
		ps, err := webhook.NewMongoPartners(ctx, d.db)
		mustOK(err, "partner store")
		ws, err := webhook.NewMongoStore(ctx, d.db)
		mustOK(err, "webhook store")
		t.partners = webhook.NewPartners(ps, d.box, d.audit)
		t.webhooks = webhook.NewService(t.partners, ws, d.sapClient, d.alerts)
		t.deliveries = ws
		t.tracker.Listen(t.webhooks)
		t.jobs = append(t.jobs, func(ctx context.Context) { t.webhooks.Run(ctx, 30*time.Second) })
	}

	if cfg.SEP10GuardEnabled {
		store, err := sep10guard.NewMongoStore(ctx, d.db)
		mustOK(err, "SEP-10 guard store")
		upstream, err := url.Parse(cfg.SEPServerURL)
		mustOK(err, "SEP-10 guard upstream")
		t.guard = sep10guard.New(store, cfg.NetworkPassphrase, upstream)
	}

	if cfg.MonitoringEnabled {
		stores := []kycwatch.Customers{d.customerStore}
		if t.typedCust != nil {
			stores = append(stores, t.typedCust)
		}
		w := kycwatch.New(kycwatch.NewMongoDecisions(d.db), d.alerts, stores...)
		t.jobs = append(t.jobs, func(ctx context.Context) {
			every(ctx, 5*time.Minute, func(ctx context.Context) {
				if err := w.Run(ctx); err != nil {
					log.Error().Err(err).Msg("kyc watch failed")
				}
			})
		})
		if cfg.ObserverHealthURL != "" {
			p := observer.NewPoller(cfg.ObserverHealthURL, cfg.ObserverSilence, t.tracker.ExpectingPayment, d.alerts)
			t.jobs = append(t.jobs, func(ctx context.Context) { every(ctx, time.Minute, p.Run) })
		}
	}

	if cfg.PayoutCheckEnabled {
		lookups := []payoutcheck.Lookup{func(ctx context.Context, id string) (string, bool, error) {
			w, err := d.withdrawalStore.Get(ctx, id)
			if errors.Is(err, withdrawal.ErrNotFound) {
				return "", false, nil
			}
			if err != nil {
				return "", false, err
			}
			return w.AmountOut, true, nil
		}}
		if t.sep31DB != nil {
			lookups = append(lookups, func(ctx context.Context, id string) (string, bool, error) {
				rec, err := t.sep31DB.Get(ctx, id)
				if errors.Is(err, sep31.ErrNotFound) {
					return "", false, nil
				}
				if err != nil {
					return "", false, err
				}
				return rec.AmountOut, true, nil
			})
		}
		c := payoutcheck.New(d.core, payoutcheck.NewMongoCursorStore(d.db), d.alerts, d.audit, lookups...)
		t.jobs = append(t.jobs, func(ctx context.Context) {
			every(ctx, cfg.ReconcileInterval, func(ctx context.Context) {
				if err := c.Run(ctx); err != nil {
					log.Error().Err(err).Msg("payout check failed")
				}
			})
		})
	}
	return t
}

// hook connects the capabilities to the Tranche 1 services they extend.
func (t *tranche2) hook(ctx context.Context, d deps, withdrawals *withdrawal.Service, reconciler *withdrawal.Reconciler, page *interactive.Handler) {
	cfg := d.cfg
	if t.quotes != nil {
		withdrawals.SetQuotes(t.quotes)
		page.EnableQuotes(t.quotes, withdrawals)
	}
	if t.checkout != nil {
		page.EnableCheckout(t.checkout, cfg.CheckoutMerchantPaysFee)
	}
	if t.sep31 != nil {
		reconciler.AddMemoSource(t.sep31)
	}
	if t.sep31 != nil || cfg.RefundsEnabled {
		reconciler.SetGrace(cfg.UnmatchedGrace)
	}
	if cfg.RefundsEnabled {
		store, err := refund.NewMongoStore(ctx, d.db)
		mustOK(err, "refund store")
		memos := refund.AnyMemos{reconciler, refund.SAPScan{Platform: d.sapClient, Seps: refundScanSeps(cfg.SEP31Enabled)}}
		t.refunds = refund.NewService(store, memos, d.horizon, cfg.DistributionAccount, d.alerts, d.audit)
		reconciler.SetReview(t.refunds)
	}
}

// refundScanSeps are the SEPs whose open SAP transactions are scanned for a
// memo before a refund is approved. SEP-31 is listed only when it is on, since
// SAP has no SEP-31 transactions otherwise.
func refundScanSeps(sep31On bool) []string {
	seps := []string{"24", "6"}
	if sep31On {
		seps = append(seps, sep31.Sep)
	}
	return seps
}

func (t *tranche2) routes(r chi.Router, d deps) {
	cfg := d.cfg
	if t.quotes != nil {
		r.Group(func(r chi.Router) {
			r.Use(auth.RequireCallbackAuth(cfg.CallbackAPISecret))
			r.Get("/rate", quote.RateHandler(t.quotes))
		})
	}
	if t.checkout != nil {
		r.Group(func(r chi.Router) {
			r.Use(auth.RequireMerchantAuth(cfg.MerchantAPISecret))
			checkout.NewPayeeHandler(d.customers, d.core).Routes(r)
			checkout.NewOrdersHandler(t.orders, d.withdrawalStore, d.sapClient).Routes(r)
		})
	}
	if t.partners != nil {
		r.Post("/partner/webhook", webhook.RegisterHandler(t.partners, cfg.SEP10JWTSecret))
	}
	if t.guard != nil {
		r.Handle("/auth", t.guard)
	}
	if cfg.AdminAPISecret != "" && (t.refunds != nil || t.deliveries != nil || (cfg.MonitoringEnabled && t.tracker != nil)) {
		r.Group(func(r chi.Router) {
			r.Use(auth.RequireAdminAuth(cfg.AdminAPISecret))
			if t.refunds != nil {
				refund.NewHandler(t.refunds).Routes(r)
			}
			if cfg.MonitoringEnabled && t.tracker != nil {
				tracker.NewHandler(t.tracker).Routes(r)
			}
			if t.deliveries != nil {
				webhook.NewHandler(t.deliveries).Routes(r)
			}
		})
	}
}

func (t *tranche2) start(ctx context.Context) {
	for _, job := range t.jobs {
		go job(ctx)
	}
}

func every(ctx context.Context, d time.Duration, fn func(context.Context)) {
	tk := time.NewTicker(d)
	defer tk.Stop()
	for {
		fn(ctx)
		select {
		case <-ctx.Done():
			return
		case <-tk.C:
		}
	}
}
