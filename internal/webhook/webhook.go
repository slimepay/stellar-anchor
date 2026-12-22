package webhook

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"syscall"
	"time"

	"aidmedium/stellar-anchor/internal/alert"
	"aidmedium/stellar-anchor/internal/sap"
	"aidmedium/stellar-anchor/internal/tracker"

	"github.com/rs/zerolog/log"
)

// Event types sent to partners.
const (
	EventPendingReceiver = "transaction.pending_receiver"
	EventPayoutSent      = "transaction.payout_sent"
	EventCompleted       = "transaction.completed"
	EventOnHold          = "transaction.on_hold"
	EventError           = "transaction.error"
)

var eventFor = map[string]string{
	"pending_receiver":        EventPendingReceiver,
	sap.StatusPendingExternal: EventPayoutSent,
	sap.StatusCompleted:       EventCompleted,
	sap.StatusOnHold:          EventOnHold,
	sap.StatusError:           EventError,
}

// Backoff is the wait before each retry. Delivery gives up once an event is
// MaxAge old.
var Backoff = []time.Duration{time.Minute, 5 * time.Minute, 30 * time.Minute, 2 * time.Hour, 6 * time.Hour}

const MaxAge = 24 * time.Hour

type Envelope struct {
	ID        string    `json:"id"`
	Type      string    `json:"type"`
	CreatedAt time.Time `json:"createdAt"`
	Data      EventData `json:"data"`
}

type EventData struct {
	TransactionID   string      `json:"transaction_id"`
	Status          string      `json:"status"`
	AmountIn        *sap.Amount `json:"amount_in,omitempty"`
	AmountOut       *sap.Amount `json:"amount_out,omitempty"`
	Fee             *sap.Amount `json:"fee,omitempty"`
	PayoutReference string      `json:"payout_reference,omitempty"`
	Message         string      `json:"message,omitempty"`
}

const (
	DeliveryPending   = "pending"
	DeliveryDelivered = "delivered"
	DeliveryFailed    = "failed"
)

// Delivery is one event on its way to one partner.
type Delivery struct {
	EventID       string
	TransactionID string
	PartnerID     string
	URL           string
	Body          []byte
	Attempts      int
	NextAt        time.Time
	Status        string
	LastStatus    int
	LastError     string
	CreatedAt     time.Time
}

type Attempt struct {
	EventID    string
	PartnerID  string
	At         time.Time
	StatusCode int
	Error      string
}

type Store interface {
	// Enqueue adds a delivery. It returns false if the event was already queued.
	Enqueue(ctx context.Context, d *Delivery) (bool, error)
	Due(ctx context.Context, now time.Time, limit int) ([]Delivery, error)
	Save(ctx context.Context, d *Delivery) error
	LogAttempt(ctx context.Context, a Attempt) error
	Get(ctx context.Context, eventID string) (*Delivery, error)
	// ForTransaction returns every delivery for a transaction, oldest first,
	// with the attempts made for each.
	ForTransaction(ctx context.Context, txID string) ([]Delivery, []Attempt, error)
}

var ErrNotFound = errors.New("not found")

type Platform interface {
	GetTransaction(ctx context.Context, id string) (*sap.Transaction, error)
}

// Service turns status changes into events and delivers them.
type Service struct {
	partners *Partners
	store    Store
	platform Platform
	alerts   alert.Alerter
	http     *http.Client
	now      func() time.Time
}

func NewService(partners *Partners, store Store, platform Platform, alerts alert.Alerter) *Service {
	return &Service{partners: partners, store: store, platform: platform, alerts: alerts, http: SafeClient(), now: time.Now}
}

// StatusChanged queues an event for the partner that created a SEP-31
// transaction, for the statuses partners are told about.
func (s *Service) StatusChanged(ctx context.Context, c tracker.Change) {
	typ, ok := eventFor[c.To]
	if !ok {
		return
	}
	tx := c.Tx
	if tx == nil || tx.Kind == "" {
		var err error
		if tx, err = s.platform.GetTransaction(ctx, c.TransactionID); err != nil {
			log.Error().Err(err).Str("tx", c.TransactionID).Msg("webhook: failed to load transaction")
			return
		}
	}
	if tx.Sep != "31" {
		return
	}
	account := ""
	if tx.Creator != nil {
		account = tx.Creator.Account
	}
	p, err := s.partners.ByAccount(ctx, account)
	if errors.Is(err, ErrNotFound) {
		return
	}
	if err != nil {
		log.Error().Err(err).Str("tx", c.TransactionID).Msg("webhook: failed to load partner")
		return
	}

	env := Envelope{
		ID:        EventID(c.TransactionID, c.To, c.At),
		Type:      typ,
		CreatedAt: c.At.UTC().Truncate(time.Second),
		Data: EventData{
			TransactionID: tx.ID, Status: c.To, AmountIn: tx.AmountIn, AmountOut: tx.AmountOut,
			PayoutReference: c.PayoutRef, Message: tx.Message,
		},
	}
	if tx.FeeDetails != nil {
		env.Data.Fee = &sap.Amount{Amount: tx.FeeDetails.Total, Asset: tx.FeeDetails.Asset}
	}
	if env.Data.PayoutReference == "" {
		env.Data.PayoutReference = tx.ExternalTransactionID
	}
	body, err := json.Marshal(env)
	if err != nil {
		return
	}
	now := s.now().UTC()
	if _, err := s.store.Enqueue(ctx, &Delivery{EventID: env.ID, TransactionID: tx.ID, PartnerID: p.ID, URL: p.URL, Body: body,
		Status: DeliveryPending, NextAt: now, CreatedAt: now}); err != nil {
		log.Error().Err(err).Str("event", env.ID).Msg("webhook: failed to queue")
	}
}

// EventID is the same for the same change, so a change is never sent as two
// events.
func EventID(txID, status string, at time.Time) string {
	sum := sha256.Sum256([]byte(txID + "|" + status + "|" + strconv.FormatInt(at.UnixNano(), 10)))
	return "evt_" + hex.EncodeToString(sum[:12])
}

func (s *Service) Run(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		s.Deliver(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Deliver sends every delivery that is due.
func (s *Service) Deliver(ctx context.Context) {
	due, err := s.store.Due(ctx, s.now().UTC(), 100)
	if err != nil {
		log.Error().Err(err).Msg("webhook: failed to list due deliveries")
		return
	}
	for i := range due {
		s.attempt(ctx, &due[i])
	}
}

func (s *Service) attempt(ctx context.Context, d *Delivery) {
	secret, err := s.partners.Secret(ctx, d.PartnerID)
	if err != nil {
		log.Error().Err(err).Str("event", d.EventID).Msg("webhook: no secret for partner")
		return
	}
	now := s.now().UTC()
	status, sendErr := s.send(ctx, d, secret, now)
	d.Attempts++
	d.LastStatus = status
	d.LastError = ""
	if sendErr != nil {
		d.LastError = sendErr.Error()
	}
	if err := s.store.LogAttempt(ctx, Attempt{EventID: d.EventID, PartnerID: d.PartnerID, At: now, StatusCode: status, Error: d.LastError}); err != nil {
		log.Error().Err(err).Str("event", d.EventID).Msg("webhook: failed to log attempt")
	}

	switch {
	case sendErr == nil && status >= 200 && status < 300:
		d.Status = DeliveryDelivered
	case d.Attempts > len(Backoff) || now.Sub(d.CreatedAt) >= MaxAge:
		d.Status = DeliveryFailed
		s.alerts.Alert(ctx, "webhook delivery failed", fmt.Sprintf("event %s to partner %s failed after %d attempts: %s", d.EventID, d.PartnerID, d.Attempts, describe(status, sendErr)))
	default:
		d.NextAt = now.Add(Backoff[d.Attempts-1])
	}
	if err := s.store.Save(ctx, d); err != nil {
		log.Error().Err(err).Str("event", d.EventID).Msg("webhook: failed to save delivery")
	}
}

func (s *Service) send(ctx context.Context, d *Delivery, secret string, now time.Time) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.URL, bytes.NewReader(d.Body))
	if err != nil {
		return 0, err
	}
	ts := now.Unix()
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(HeaderTimestamp, strconv.FormatInt(ts, 10))
	req.Header.Set(HeaderSignature, Sign(secret, ts, d.Body))
	resp, err := s.http.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	return resp.StatusCode, nil
}

// Redeliver queues a failed delivery again, by hand.
func (s *Service) Redeliver(ctx context.Context, eventID string) error {
	d, err := s.store.Get(ctx, eventID)
	if err != nil {
		return err
	}
	d.Status, d.NextAt, d.Attempts, d.CreatedAt = DeliveryPending, s.now().UTC(), 0, s.now().UTC()
	return s.store.Save(ctx, d)
}

func describe(status int, err error) string {
	if err != nil {
		return err.Error()
	}
	return "http " + strconv.Itoa(status)
}

// SafeClient refuses to connect to loopback, private and link-local
// addresses, so a partner URL can never reach the internal network.
func SafeClient() *http.Client {
	dialer := &net.Dialer{Timeout: 10 * time.Second, Control: func(_, address string, _ syscall.RawConn) error {
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			return err
		}
		ip := net.ParseIP(host)
		if ip == nil || !publicIP(ip) {
			return fmt.Errorf("refusing to deliver to %s", host)
		}
		return nil
	}}
	return &http.Client{
		Timeout:   15 * time.Second,
		Transport: &http.Transport{DialContext: dialer.DialContext, TLSHandshakeTimeout: 10 * time.Second},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func publicIP(ip net.IP) bool {
	return !(ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsUnspecified() || ip.IsMulticast() || ip.IsInterfaceLocalMulticast())
}

func randomSecret() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "whsec_" + hex.EncodeToString(b), nil
}
