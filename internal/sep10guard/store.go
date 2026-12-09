package sep10guard

import (
	"context"
	"sync"
	"time"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// MongoStore keeps used challenge hashes in sep10_challenges. A TTL index
// removes each one after it expires.
type MongoStore struct{ coll *mongo.Collection }

func NewMongoStore(ctx context.Context, db *mongo.Database) (*MongoStore, error) {
	coll := db.Collection("sep10_challenges")
	_, err := coll.Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys: bson.D{{Key: "expires_at", Value: 1}}, Options: options.Index().SetExpireAfterSeconds(0)})
	if err != nil {
		return nil, err
	}
	return &MongoStore{coll: coll}, nil
}

func (s *MongoStore) Reserve(ctx context.Context, hash string, expires time.Time) error {
	// Mongo's TTL monitor runs about once a minute, so an expired entry may
	// still be there; replace it instead of refusing.
	res, err := s.coll.UpdateOne(ctx,
		bson.M{"_id": hash, "expires_at": bson.M{"$lte": time.Now().UTC()}},
		bson.M{"$set": bson.M{"expires_at": expires.UTC()}})
	if err != nil {
		return err
	}
	if res.MatchedCount == 1 {
		return nil
	}
	_, err = s.coll.InsertOne(ctx, bson.M{"_id": hash, "expires_at": expires.UTC()})
	if mongo.IsDuplicateKeyError(err) {
		return ErrUsed
	}
	return err
}

func (s *MongoStore) Release(ctx context.Context, hash string) error {
	_, err := s.coll.DeleteOne(ctx, bson.M{"_id": hash})
	return err
}

type MemStore struct {
	mu  sync.Mutex
	m   map[string]time.Time
	now func() time.Time
}

func NewMemStore() *MemStore { return &MemStore{m: map[string]time.Time{}, now: time.Now} }

func (s *MemStore) Reserve(_ context.Context, hash string, expires time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if exp, ok := s.m[hash]; ok && exp.After(s.now()) {
		return ErrUsed
	}
	s.m[hash] = expires
	return nil
}

func (s *MemStore) Release(_ context.Context, hash string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, hash)
	return nil
}
