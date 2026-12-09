package quote

import (
	"context"
	"errors"
	"sync"
	"time"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
)

type Store interface {
	Create(ctx context.Context, q *Quote) error
	Get(ctx context.Context, id string) (*Quote, error)
	// Bind records the transaction a quote pays for. It fails with ErrUsed if
	// the quote is already bound to another transaction.
	Bind(ctx context.Context, id, transactionID string) error
}

type document struct {
	ID            string      `bson:"_id"`
	Type          string      `bson:"type"`
	SellAsset     string      `bson:"sell_asset"`
	SellAmount    string      `bson:"sell_amount"`
	BuyAsset      string      `bson:"buy_asset"`
	BuyAmount     string      `bson:"buy_amount"`
	Price         string      `bson:"price"`
	FeeTotal      string      `bson:"fee_total"`
	FeeAsset      string      `bson:"fee_asset"`
	FeeDetails    []FeeDetail `bson:"fee_details,omitempty"`
	Rate          string      `bson:"rate"`
	RateSource    string      `bson:"rate_source"`
	RateFetchedAt time.Time   `bson:"rate_fetched_at"`
	ExpiresAt     time.Time   `bson:"expires_at"`
	ClientID      string      `bson:"client_id,omitempty"`
	Reference     string      `bson:"reference,omitempty"`
	TransactionID string      `bson:"transaction_id,omitempty"`
	CreatedAt     time.Time   `bson:"created_at"`
}

type MongoStore struct{ coll *mongo.Collection }

func NewMongoStore(db *mongo.Database) *MongoStore {
	return &MongoStore{coll: db.Collection("quotes")}
}

func (s *MongoStore) Create(ctx context.Context, q *Quote) error {
	_, err := s.coll.InsertOne(ctx, document(*q))
	return err
}

func (s *MongoStore) Get(ctx context.Context, id string) (*Quote, error) {
	var doc document
	err := s.coll.FindOne(ctx, bson.M{"_id": id}).Decode(&doc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	q := Quote(doc)
	return &q, nil
}

func (s *MongoStore) Bind(ctx context.Context, id, transactionID string) error {
	filter := bson.M{"_id": id, "$or": bson.A{
		bson.M{"transaction_id": bson.M{"$exists": false}},
		bson.M{"transaction_id": transactionID},
	}}
	res, err := s.coll.UpdateOne(ctx, filter, bson.M{"$set": bson.M{"transaction_id": transactionID}})
	if err != nil {
		return err
	}
	if res.MatchedCount == 0 {
		return ErrUsed
	}
	return nil
}

// MemStore keeps quotes in memory, for tests.
type MemStore struct {
	mu sync.Mutex
	M  map[string]Quote
}

func NewMemStore() *MemStore { return &MemStore{M: map[string]Quote{}} }

func (s *MemStore) Create(_ context.Context, q *Quote) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.M[q.ID] = *q
	return nil
}

func (s *MemStore) Get(_ context.Context, id string) (*Quote, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	q, ok := s.M[id]
	if !ok {
		return nil, ErrNotFound
	}
	return &q, nil
}

func (s *MemStore) Bind(_ context.Context, id, transactionID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	q, ok := s.M[id]
	if !ok {
		return ErrNotFound
	}
	if q.TransactionID != "" && q.TransactionID != transactionID {
		return ErrUsed
	}
	q.TransactionID = transactionID
	s.M[id] = q
	return nil
}
