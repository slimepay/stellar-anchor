// Package payoutcheck reads core's payout list and reports any payout that was
// claimed for a bank transfer more than once, carries the wrong reference, or
// belongs to no transaction the Business Server knows (E5).
package payoutcheck

import (
	"context"
	"errors"
	"fmt"

	"aidmedium/stellar-anchor/internal/alert"
	"aidmedium/stellar-anchor/internal/audit"
	"aidmedium/stellar-anchor/internal/money"
	"aidmedium/stellar-anchor/internal/payout"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

type Lister interface {
	List(ctx context.Context, since string) ([]payout.Payout, error)
}

// Lookup returns the naira amount the Business Server expects to pay out for a
// transaction, and false if it has no record of it.
type Lookup func(ctx context.Context, txID string) (amountOut string, found bool, err error)

type CursorStore interface {
	Cursor(ctx context.Context) (string, error)
	SetCursor(ctx context.Context, cursor string) error
}

type Checker struct {
	core    Lister
	lookups []Lookup
	cursors CursorStore
	alerts  alert.Alerter
	audit   audit.Logger
	// seen holds payouts already checked at the cursor time, since core lists
	// from the cursor inclusive.
	seen map[string]bool
}

func New(core Lister, cursors CursorStore, alerts alert.Alerter, log audit.Logger, lookups ...Lookup) *Checker {
	return &Checker{core: core, lookups: lookups, cursors: cursors, alerts: alerts, audit: log, seen: map[string]bool{}}
}

// Run checks every payout updated since the last run.
func (c *Checker) Run(ctx context.Context) error {
	cursor, err := c.cursors.Cursor(ctx)
	if err != nil {
		return err
	}
	for range 50 {
		list, err := c.core.List(ctx, cursor)
		if err != nil {
			return err
		}
		fresh := 0
		for _, p := range list {
			key := p.TransactionID + "|" + p.Updated
			if c.seen[key] {
				continue
			}
			fresh++
			if err := c.check(ctx, p); err != nil {
				return err
			}
			if p.Updated != cursor {
				cursor, c.seen = p.Updated, map[string]bool{}
			}
			c.seen[key] = true
		}
		if err := c.cursors.SetCursor(ctx, cursor); err != nil {
			return err
		}
		if fresh == 0 || len(list) < 200 {
			return nil
		}
	}
	return nil
}

func (c *Checker) check(ctx context.Context, p payout.Payout) error {
	var problems []string
	if p.TransferAttempts > 1 {
		problems = append(problems, fmt.Sprintf("claimed for a bank transfer %d times", p.TransferAttempts))
	}
	if p.Reference != "" && p.Reference != "anchor-"+p.TransactionID {
		problems = append(problems, "reference "+p.Reference+" is not anchor-"+p.TransactionID)
	}
	amount, found, err := c.lookup(ctx, p.TransactionID)
	if err != nil {
		return err
	}
	switch {
	case !found:
		problems = append(problems, "no withdrawal or SEP-31 record for this transaction")
	case !money.Equal(amount, p.Amount):
		problems = append(problems, fmt.Sprintf("amount %s, expected %s", p.Amount, amount))
	}
	if len(problems) == 0 {
		return nil
	}
	detail := fmt.Sprintf("%s: %v", p.TransactionID, problems)
	c.alerts.Alert(ctx, "payout check", detail)
	c.audit.Record(ctx, audit.Entry{Action: "payout.check_failed", TransactionID: p.TransactionID,
		Detail: map[string]string{"problems": fmt.Sprint(problems), "transfer_attempts": fmt.Sprint(p.TransferAttempts)}})
	return nil
}

func (c *Checker) lookup(ctx context.Context, txID string) (string, bool, error) {
	for _, l := range c.lookups {
		amount, found, err := l(ctx, txID)
		if err != nil || found {
			return amount, found, err
		}
	}
	return "", false, nil
}

type MongoCursorStore struct{ coll *mongo.Collection }

func NewMongoCursorStore(db *mongo.Database) *MongoCursorStore {
	return &MongoCursorStore{coll: db.Collection("reconcile_state")}
}

func (s *MongoCursorStore) Cursor(ctx context.Context) (string, error) {
	var doc struct {
		Cursor string `bson:"cursor"`
	}
	err := s.coll.FindOne(ctx, bson.M{"_id": "payout_check"}).Decode(&doc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return "", nil
	}
	return doc.Cursor, err
}

func (s *MongoCursorStore) SetCursor(ctx context.Context, cursor string) error {
	_, err := s.coll.UpdateOne(ctx, bson.M{"_id": "payout_check"},
		bson.M{"$set": bson.M{"cursor": cursor}}, options.Update().SetUpsert(true))
	return err
}
