// Package kycwatch alerts on repeated failed KYC (3.9). It reads the audit
// log's kyc.decision entries, so the customer code is unchanged, and groups
// rejections by Stellar account and by ID number.
package kycwatch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"aidmedium/stellar-anchor/internal/alert"
	"aidmedium/stellar-anchor/internal/audit"
	"aidmedium/stellar-anchor/internal/customer"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
)

const (
	Window    = 24 * time.Hour
	Threshold = 3
)

type Decisions interface {
	// Rejections returns kyc.decision entries with status REJECTED since a time.
	Rejections(ctx context.Context, since time.Time) ([]audit.Entry, error)
}

type Customers interface {
	Get(ctx context.Context, id string) (*customer.Customer, error)
}

type Watcher struct {
	decisions Decisions
	customers []Customers
	alerts    alert.Alerter
	now       func() time.Time
	// alerted remembers when each key last alerted, so one burst alerts once.
	alerted map[string]time.Time
}

func New(d Decisions, alerts alert.Alerter, customers ...Customers) *Watcher {
	return &Watcher{decisions: d, customers: customers, alerts: alerts, now: time.Now, alerted: map[string]time.Time{}}
}

func (w *Watcher) Run(ctx context.Context) error {
	now := w.now()
	entries, err := w.decisions.Rejections(ctx, now.Add(-Window))
	if err != nil {
		return err
	}
	counts := map[string]int{}
	labels := map[string]string{}
	for _, e := range entries {
		c, err := w.customer(ctx, e.CustomerID)
		if err != nil {
			return err
		}
		if c == nil {
			continue
		}
		if c.Account != "" {
			k := "account:" + c.Account
			counts[k]++
			labels[k] = "account " + c.Account
		}
		if id := c.Fields["id_number"]; id != "" {
			// The ID number itself never leaves this function.
			sum := sha256.Sum256([]byte(id))
			k := "id:" + hex.EncodeToString(sum[:])
			counts[k]++
			labels[k] = "one ID number (hash " + hex.EncodeToString(sum[:4]) + ")"
		}
	}
	for k, n := range counts {
		if n < Threshold {
			continue
		}
		if at, ok := w.alerted[k]; ok && now.Sub(at) < Window {
			continue
		}
		w.alerted[k] = now
		w.alerts.Alert(ctx, "repeated failed KYC", fmt.Sprintf("%d rejections in 24 hours for %s", n, labels[k]))
	}
	for k, at := range w.alerted {
		if now.Sub(at) >= Window {
			delete(w.alerted, k)
		}
	}
	return nil
}

func (w *Watcher) customer(ctx context.Context, id string) (*customer.Customer, error) {
	for _, s := range w.customers {
		c, err := s.Get(ctx, id)
		if errors.Is(err, customer.ErrNotFound) {
			continue
		}
		return c, err
	}
	return nil, nil
}

// MongoDecisions reads the audit_log collection the audit package writes.
type MongoDecisions struct{ coll *mongo.Collection }

func NewMongoDecisions(db *mongo.Database) *MongoDecisions {
	return &MongoDecisions{coll: db.Collection("audit_log")}
}

func (m *MongoDecisions) Rejections(ctx context.Context, since time.Time) ([]audit.Entry, error) {
	cur, err := m.coll.Find(ctx, bson.M{"action": "kyc.decision", "detail.status": customer.StatusRejected,
		"at": bson.M{"$gte": since.UTC()}})
	if err != nil {
		return nil, err
	}
	var out []audit.Entry
	return out, cur.All(ctx, &out)
}
