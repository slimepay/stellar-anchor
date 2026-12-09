package tracker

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

type stateDoc struct {
	TransactionID string    `bson:"_id"`
	Sep           string    `bson:"sep"`
	Status        string    `bson:"status"`
	Open          bool      `bson:"open"`
	Since         time.Time `bson:"since"`
	PayoutRef     string    `bson:"payout_ref,omitempty"`
	StuckAlerted  bool      `bson:"stuck_alerted"`
	PayoutSentAt  time.Time `bson:"payout_sent_at,omitempty"`
	UpdatedAt     time.Time `bson:"updated_at"`
}

type changeDoc struct {
	TransactionID string    `bson:"transaction_id"`
	Sep           string    `bson:"sep"`
	From          string    `bson:"from"`
	To            string    `bson:"to"`
	At            time.Time `bson:"at"`
	PayoutRef     string    `bson:"payout_ref,omitempty"`
	Source        string    `bson:"source"`
}

type latencyDoc struct {
	TransactionID   string    `bson:"_id"`
	Sep             string    `bson:"sep"`
	PaymentClosedAt time.Time `bson:"payment_closed_at"`
	PayoutSentAt    time.Time `bson:"payout_sent_at"`
	CompletedAt     time.Time `bson:"completed_at"`
}

// MongoStore keeps the latest state in transaction_states, every change in
// transaction_status_history and completed timings in transaction_latency.
type MongoStore struct {
	states, history, latency *mongo.Collection
}

func NewMongoStore(ctx context.Context, db *mongo.Database) (*MongoStore, error) {
	s := &MongoStore{
		states:  db.Collection("transaction_states"),
		history: db.Collection("transaction_status_history"),
		latency: db.Collection("transaction_latency"),
	}
	if _, err := s.history.Indexes().CreateOne(ctx, mongo.IndexModel{Keys: bson.D{{Key: "transaction_id", Value: 1}, {Key: "at", Value: 1}}}); err != nil {
		return nil, err
	}
	if _, err := s.states.Indexes().CreateOne(ctx, mongo.IndexModel{Keys: bson.D{{Key: "open", Value: 1}}}); err != nil {
		return nil, err
	}
	if _, err := s.latency.Indexes().CreateOne(ctx, mongo.IndexModel{Keys: bson.D{{Key: "completed_at", Value: 1}}}); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *MongoStore) State(ctx context.Context, txID string) (*State, error) {
	var d stateDoc
	err := s.states.FindOne(ctx, bson.M{"_id": txID}).Decode(&d)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	st := fromStateDoc(d)
	return &st, nil
}

func (s *MongoStore) SaveState(ctx context.Context, st *State) error {
	d := stateDoc{TransactionID: st.TransactionID, Sep: st.Sep, Status: st.Status, Open: !Final(st.Status), Since: st.Since,
		PayoutRef: st.PayoutRef, StuckAlerted: st.StuckAlerted, PayoutSentAt: st.PayoutSentAt, UpdatedAt: st.UpdatedAt}
	_, err := s.states.ReplaceOne(ctx, bson.M{"_id": st.TransactionID}, d, options.Replace().SetUpsert(true))
	return err
}

func (s *MongoStore) OpenStates(ctx context.Context) ([]State, error) {
	cur, err := s.states.Find(ctx, bson.M{"open": true})
	if err != nil {
		return nil, err
	}
	var docs []stateDoc
	if err := cur.All(ctx, &docs); err != nil {
		return nil, err
	}
	out := make([]State, len(docs))
	for i, d := range docs {
		out[i] = fromStateDoc(d)
	}
	return out, nil
}

func (s *MongoStore) AppendChange(ctx context.Context, c Change) error {
	_, err := s.history.InsertOne(ctx, changeDoc{TransactionID: c.TransactionID, Sep: c.Sep, From: c.From, To: c.To, At: c.At, PayoutRef: c.PayoutRef, Source: c.Source})
	return err
}

func (s *MongoStore) History(ctx context.Context, txID string) ([]Change, error) {
	cur, err := s.history.Find(ctx, bson.M{"transaction_id": txID}, options.Find().SetSort(bson.D{{Key: "at", Value: 1}}))
	if err != nil {
		return nil, err
	}
	var docs []changeDoc
	if err := cur.All(ctx, &docs); err != nil {
		return nil, err
	}
	out := make([]Change, len(docs))
	for i, d := range docs {
		out[i] = Change{TransactionID: d.TransactionID, Sep: d.Sep, From: d.From, To: d.To, At: d.At, PayoutRef: d.PayoutRef, Source: d.Source}
	}
	return out, nil
}

func (s *MongoStore) SaveLatency(ctx context.Context, l Latency) error {
	d := latencyDoc(l)
	_, err := s.latency.ReplaceOne(ctx, bson.M{"_id": l.TransactionID}, d, options.Replace().SetUpsert(true))
	return err
}

func (s *MongoStore) Latencies(ctx context.Context, since time.Time) ([]Latency, error) {
	cur, err := s.latency.Find(ctx, bson.M{"completed_at": bson.M{"$gte": since}})
	if err != nil {
		return nil, err
	}
	var docs []latencyDoc
	if err := cur.All(ctx, &docs); err != nil {
		return nil, err
	}
	out := make([]Latency, len(docs))
	for i, d := range docs {
		out[i] = Latency(d)
	}
	return out, nil
}

func fromStateDoc(d stateDoc) State {
	return State{TransactionID: d.TransactionID, Sep: d.Sep, Status: d.Status, Since: d.Since, PayoutRef: d.PayoutRef,
		StuckAlerted: d.StuckAlerted, PayoutSentAt: d.PayoutSentAt, UpdatedAt: d.UpdatedAt}
}

// MemStore keeps everything in memory, for tests.
type MemStore struct {
	mu      sync.Mutex
	States  map[string]State
	Changes []Change
	Lat     map[string]Latency
}

func NewMemStore() *MemStore {
	return &MemStore{States: map[string]State{}, Lat: map[string]Latency{}}
}

func (m *MemStore) State(_ context.Context, txID string) (*State, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	st, ok := m.States[txID]
	if !ok {
		return nil, ErrNotFound
	}
	return &st, nil
}

func (m *MemStore) SaveState(_ context.Context, st *State) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.States[st.TransactionID] = *st
	return nil
}

func (m *MemStore) OpenStates(context.Context) ([]State, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []State
	for _, st := range m.States {
		if !Final(st.Status) {
			out = append(out, st)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].TransactionID < out[j].TransactionID })
	return out, nil
}

func (m *MemStore) AppendChange(_ context.Context, c Change) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	c.Tx = nil
	m.Changes = append(m.Changes, c)
	return nil
}

func (m *MemStore) History(_ context.Context, txID string) ([]Change, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Change
	for _, c := range m.Changes {
		if c.TransactionID == txID {
			out = append(out, c)
		}
	}
	return out, nil
}

func (m *MemStore) SaveLatency(_ context.Context, l Latency) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Lat[l.TransactionID] = l
	return nil
}

func (m *MemStore) Latencies(_ context.Context, since time.Time) ([]Latency, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Latency
	for _, l := range m.Lat {
		if !l.CompletedAt.Before(since) {
			out = append(out, l)
		}
	}
	return out, nil
}
