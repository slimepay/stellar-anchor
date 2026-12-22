package webhook

import (
	"context"
	"errors"
	"sort"
	"sync"
	"time"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

type deliveryDoc struct {
	EventID       string    `bson:"_id"`
	TransactionID string    `bson:"transaction_id,omitempty"`
	PartnerID     string    `bson:"partner_id"`
	URL           string    `bson:"url"`
	Body          []byte    `bson:"body"`
	Attempts      int       `bson:"attempts"`
	NextAt        time.Time `bson:"next_at"`
	Status        string    `bson:"status"`
	LastStatus    int       `bson:"last_status"`
	LastError     string    `bson:"last_error,omitempty"`
	CreatedAt     time.Time `bson:"created_at"`
}

type attemptDoc struct {
	EventID    string    `bson:"event_id"`
	PartnerID  string    `bson:"partner_id"`
	At         time.Time `bson:"at"`
	StatusCode int       `bson:"status_code"`
	Error      string    `bson:"error,omitempty"`
}

// MongoStore keeps deliveries in webhook_deliveries, keyed on the event id,
// and every attempt in webhook_attempts.
type MongoStore struct{ deliveries, attempts *mongo.Collection }

func NewMongoStore(ctx context.Context, db *mongo.Database) (*MongoStore, error) {
	s := &MongoStore{deliveries: db.Collection("webhook_deliveries"), attempts: db.Collection("webhook_attempts")}
	if _, err := s.deliveries.Indexes().CreateOne(ctx, mongo.IndexModel{Keys: bson.D{{Key: "status", Value: 1}, {Key: "next_at", Value: 1}}}); err != nil {
		return nil, err
	}
	if _, err := s.deliveries.Indexes().CreateOne(ctx, mongo.IndexModel{Keys: bson.D{{Key: "transaction_id", Value: 1}}}); err != nil {
		return nil, err
	}
	if _, err := s.attempts.Indexes().CreateOne(ctx, mongo.IndexModel{Keys: bson.D{{Key: "event_id", Value: 1}}}); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *MongoStore) Enqueue(ctx context.Context, d *Delivery) (bool, error) {
	_, err := s.deliveries.InsertOne(ctx, deliveryDoc(*d))
	if mongo.IsDuplicateKeyError(err) {
		return false, nil
	}
	return err == nil, err
}

func (s *MongoStore) Due(ctx context.Context, now time.Time, limit int) ([]Delivery, error) {
	cur, err := s.deliveries.Find(ctx, bson.M{"status": DeliveryPending, "next_at": bson.M{"$lte": now}},
		options.Find().SetSort(bson.D{{Key: "next_at", Value: 1}}).SetLimit(int64(limit)))
	if err != nil {
		return nil, err
	}
	var docs []deliveryDoc
	if err := cur.All(ctx, &docs); err != nil {
		return nil, err
	}
	out := make([]Delivery, len(docs))
	for i, d := range docs {
		out[i] = Delivery(d)
	}
	return out, nil
}

func (s *MongoStore) Save(ctx context.Context, d *Delivery) error {
	_, err := s.deliveries.ReplaceOne(ctx, bson.M{"_id": d.EventID}, deliveryDoc(*d))
	return err
}

func (s *MongoStore) LogAttempt(ctx context.Context, a Attempt) error {
	_, err := s.attempts.InsertOne(ctx, attemptDoc(a))
	return err
}

func (s *MongoStore) Get(ctx context.Context, eventID string) (*Delivery, error) {
	var d deliveryDoc
	err := s.deliveries.FindOne(ctx, bson.M{"_id": eventID}).Decode(&d)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	out := Delivery(d)
	return &out, nil
}

func (s *MongoStore) ForTransaction(ctx context.Context, txID string) ([]Delivery, []Attempt, error) {
	cur, err := s.deliveries.Find(ctx, bson.M{"transaction_id": txID}, options.Find().SetSort(bson.D{{Key: "created_at", Value: 1}}))
	if err != nil {
		return nil, nil, err
	}
	var docs []deliveryDoc
	if err := cur.All(ctx, &docs); err != nil {
		return nil, nil, err
	}
	if len(docs) == 0 {
		return nil, nil, nil
	}
	out := make([]Delivery, len(docs))
	ids := make([]string, len(docs))
	for i, d := range docs {
		out[i] = Delivery(d)
		ids[i] = d.EventID
	}
	acur, err := s.attempts.Find(ctx, bson.M{"event_id": bson.M{"$in": ids}}, options.Find().SetSort(bson.D{{Key: "at", Value: 1}}))
	if err != nil {
		return nil, nil, err
	}
	var adocs []attemptDoc
	if err := acur.All(ctx, &adocs); err != nil {
		return nil, nil, err
	}
	attempts := make([]Attempt, len(adocs))
	for i, a := range adocs {
		attempts[i] = Attempt(a)
	}
	return out, attempts, nil
}

// MemStore keeps deliveries in memory, for tests.
type MemStore struct {
	mu       sync.Mutex
	M        map[string]Delivery
	Attempts []Attempt
}

func NewMemStore() *MemStore { return &MemStore{M: map[string]Delivery{}} }

func (s *MemStore) Enqueue(_ context.Context, d *Delivery) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.M[d.EventID]; ok {
		return false, nil
	}
	s.M[d.EventID] = *d
	return true, nil
}

func (s *MemStore) Due(_ context.Context, now time.Time, limit int) ([]Delivery, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Delivery
	for _, d := range s.M {
		if d.Status == DeliveryPending && !d.NextAt.After(now) {
			out = append(out, d)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].NextAt.Before(out[j].NextAt) })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *MemStore) Save(_ context.Context, d *Delivery) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.M[d.EventID] = *d
	return nil
}

func (s *MemStore) LogAttempt(_ context.Context, a Attempt) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Attempts = append(s.Attempts, a)
	return nil
}

func (s *MemStore) Get(_ context.Context, eventID string) (*Delivery, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.M[eventID]
	if !ok {
		return nil, ErrNotFound
	}
	return &d, nil
}

func (s *MemStore) ForTransaction(_ context.Context, txID string) ([]Delivery, []Attempt, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Delivery
	events := map[string]bool{}
	for _, d := range s.M {
		if d.TransactionID == txID {
			out = append(out, d)
			events[d.EventID] = true
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	var attempts []Attempt
	for _, a := range s.Attempts {
		if events[a.EventID] {
			attempts = append(attempts, a)
		}
	}
	return out, attempts, nil
}
