package checkout

import (
	"context"
	"errors"
	"math/big"
	"sort"
	"sync"
	"time"

	"aidmedium/stellar-anchor/internal/money"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

type document struct {
	OrderID       string    `bson:"_id"`
	MerchantID    string    `bson:"merchant_id"`
	MerchantName  string    `bson:"merchant_name"`
	AmountNGN     string    `bson:"amount_ngn"`
	Asset         string    `bson:"asset"`
	TransactionID string    `bson:"transaction_id"`
	Shopper       string    `bson:"shopper"`
	BoundAt       time.Time `bson:"bound_at"`
}

// MongoStore keeps orders in checkout_orders. The order id is the _id and the
// transaction id has its own unique index, so neither can be bound twice.
type MongoStore struct{ coll *mongo.Collection }

func NewMongoStore(ctx context.Context, db *mongo.Database) (*MongoStore, error) {
	coll := db.Collection("checkout_orders")
	_, err := coll.Indexes().CreateMany(ctx, []mongo.IndexModel{
		{Keys: bson.D{{Key: "transaction_id", Value: 1}}, Options: options.Index().SetUnique(true)},
		{Keys: bson.D{{Key: "merchant_id", Value: 1}, {Key: "bound_at", Value: 1}}},
	})
	if err != nil {
		return nil, err
	}
	return &MongoStore{coll: coll}, nil
}

func (s *MongoStore) Bind(ctx context.Context, o *Order) error {
	_, err := s.coll.InsertOne(ctx, document(*o))
	if mongo.IsDuplicateKeyError(err) {
		return ErrOrderTaken
	}
	return err
}

func (s *MongoStore) ForTransaction(ctx context.Context, txID string) (*Order, error) {
	var doc document
	err := s.coll.FindOne(ctx, bson.M{"transaction_id": txID}).Decode(&doc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	o := Order(doc)
	return &o, nil
}

func (s *MongoStore) MerchantTotalSince(ctx context.Context, merchantID string, t time.Time) (*big.Rat, error) {
	cur, err := s.coll.Find(ctx, bson.M{"merchant_id": merchantID, "bound_at": bson.M{"$gte": t}})
	if err != nil {
		return nil, err
	}
	var docs []document
	if err := cur.All(ctx, &docs); err != nil {
		return nil, err
	}
	total := new(big.Rat)
	for _, d := range docs {
		if a, err := money.Parse(d.AmountNGN); err == nil {
			total.Add(total, a)
		}
	}
	return total, nil
}

// MemStore keeps orders in memory, for tests.
type MemStore struct {
	mu sync.Mutex
	M  map[string]Order
}

func NewMemStore() *MemStore { return &MemStore{M: map[string]Order{}} }

func (s *MemStore) Bind(_ context.Context, o *Order) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.M[o.OrderID]; ok {
		return ErrOrderTaken
	}
	for _, other := range s.M {
		if other.TransactionID == o.TransactionID {
			return ErrOrderTaken
		}
	}
	s.M[o.OrderID] = *o
	return nil
}

func (s *MemStore) ForTransaction(_ context.Context, txID string) (*Order, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, o := range s.M {
		if o.TransactionID == txID {
			cp := o
			return &cp, nil
		}
	}
	return nil, ErrNotFound
}

func (s *MemStore) MerchantTotalSince(_ context.Context, merchantID string, t time.Time) (*big.Rat, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	total := new(big.Rat)
	for _, o := range s.M {
		if o.MerchantID == merchantID && !o.BoundAt.Before(t) {
			a, _ := money.Parse(o.AmountNGN)
			total.Add(total, a)
		}
	}
	return total, nil
}

// ForOrder returns the order with this id.
func (s *MongoStore) ForOrder(ctx context.Context, orderID string) (*Order, error) {
	var doc document
	err := s.coll.FindOne(ctx, bson.M{"_id": orderID}).Decode(&doc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	o := Order(doc)
	return &o, nil
}

// ForMerchant lists the merchant's orders, newest first.
func (s *MongoStore) ForMerchant(ctx context.Context, merchantID string, limit int) ([]Order, error) {
	cur, err := s.coll.Find(ctx, bson.M{"merchant_id": merchantID},
		options.Find().SetSort(bson.D{{Key: "bound_at", Value: -1}}).SetLimit(int64(limit)))
	if err != nil {
		return nil, err
	}
	var docs []document
	if err := cur.All(ctx, &docs); err != nil {
		return nil, err
	}
	out := make([]Order, 0, len(docs))
	for _, d := range docs {
		out = append(out, Order(d))
	}
	return out, nil
}

func (s *MemStore) ForOrder(_ context.Context, orderID string) (*Order, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o, ok := s.M[orderID]
	if !ok {
		return nil, ErrNotFound
	}
	return &o, nil
}

func (s *MemStore) ForMerchant(_ context.Context, merchantID string, limit int) ([]Order, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Order
	for _, o := range s.M {
		if o.MerchantID == merchantID {
			out = append(out, o)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].BoundAt.After(out[j].BoundAt) })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}
