package refund

import (
	"context"
	"errors"
	"slices"
	"sort"
	"sync"
	"time"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

type document struct {
	TxHash       string    `bson:"_id"`
	From         string    `bson:"from"`
	Asset        string    `bson:"asset"`
	Amount       string    `bson:"amount"`
	Memo         string    `bson:"memo,omitempty"`
	Reason       string    `bson:"reason"`
	Status       Status    `bson:"status"`
	SeenAt       time.Time `bson:"seen_at"`
	MarkedBy     string    `bson:"marked_by,omitempty"`
	MarkedAt     time.Time `bson:"marked_at,omitempty"`
	ApprovedBy   string    `bson:"approved_by,omitempty"`
	ApprovedAt   time.Time `bson:"approved_at,omitempty"`
	RefundTxHash string    `bson:"refund_tx_hash,omitempty"`
	RefundedAt   time.Time `bson:"refunded_at,omitempty"`
}

// MongoStore keeps held payments in unmatched_payments, keyed on the payment's
// transaction hash. A refund hash can be recorded against one payment only.
type MongoStore struct{ coll *mongo.Collection }

func NewMongoStore(ctx context.Context, db *mongo.Database) (*MongoStore, error) {
	coll := db.Collection("unmatched_payments")
	_, err := coll.Indexes().CreateMany(ctx, []mongo.IndexModel{
		{Keys: bson.D{{Key: "status", Value: 1}, {Key: "seen_at", Value: 1}}},
		{Keys: bson.D{{Key: "refund_tx_hash", Value: 1}}, Options: options.Index().SetUnique(true).
			SetPartialFilterExpression(bson.M{"refund_tx_hash": bson.M{"$type": "string"}})},
	})
	if err != nil {
		return nil, err
	}
	return &MongoStore{coll: coll}, nil
}

func (s *MongoStore) Insert(ctx context.Context, p *Payment) error {
	_, err := s.coll.InsertOne(ctx, document(*p))
	if mongo.IsDuplicateKeyError(err) {
		return ErrExists
	}
	return err
}

func (s *MongoStore) Get(ctx context.Context, txHash string) (*Payment, error) {
	var doc document
	err := s.coll.FindOne(ctx, bson.M{"_id": txHash}).Decode(&doc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	p := Payment(doc)
	return &p, nil
}

func (s *MongoStore) List(ctx context.Context, statuses []Status, limit int) ([]Payment, error) {
	filter := bson.M{}
	if len(statuses) > 0 {
		filter["status"] = bson.M{"$in": statuses}
	}
	cur, err := s.coll.Find(ctx, filter, options.Find().SetSort(bson.D{{Key: "seen_at", Value: -1}}).SetLimit(int64(limit)))
	if err != nil {
		return nil, err
	}
	var docs []document
	if err := cur.All(ctx, &docs); err != nil {
		return nil, err
	}
	out := make([]Payment, len(docs))
	for i, d := range docs {
		out[i] = Payment(d)
	}
	return out, nil
}

func (s *MongoStore) Transition(ctx context.Context, p *Payment, from Status) (bool, error) {
	res, err := s.coll.ReplaceOne(ctx, bson.M{"_id": p.TxHash, "status": from}, document(*p))
	if mongo.IsDuplicateKeyError(err) {
		return false, ErrBadRefund
	}
	if err != nil {
		return false, err
	}
	return res.MatchedCount == 1, nil
}

type MemStore struct {
	mu sync.Mutex
	m  map[string]Payment
}

func NewMemStore() *MemStore { return &MemStore{m: map[string]Payment{}} }

func (s *MemStore) Insert(_ context.Context, p *Payment) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.m[p.TxHash]; ok {
		return ErrExists
	}
	s.m[p.TxHash] = *p
	return nil
}

func (s *MemStore) Get(_ context.Context, txHash string) (*Payment, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.m[txHash]
	if !ok {
		return nil, ErrNotFound
	}
	return &p, nil
}

func (s *MemStore) List(_ context.Context, statuses []Status, limit int) ([]Payment, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Payment
	for _, p := range s.m {
		if len(statuses) == 0 || slices.Contains(statuses, p.Status) {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].SeenAt.After(out[j].SeenAt) })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *MemStore) Transition(_ context.Context, p *Payment, from Status) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.m[p.TxHash]
	if !ok || cur.Status != from {
		return false, nil
	}
	if p.RefundTxHash != "" {
		for h, o := range s.m {
			if h != p.TxHash && o.RefundTxHash == p.RefundTxHash {
				return false, ErrBadRefund
			}
		}
	}
	s.m[p.TxHash] = *p
	return true, nil
}
