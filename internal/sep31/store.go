package sep31

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"aidmedium/stellar-anchor/internal/secure"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

const (
	ReconcilePending  = "pending"
	ReconcileOK       = "ok"
	ReconcileMismatch = "mismatch"
)

// Receive is the Business Server's record of one SEP-31 transaction: what the
// partner must send, and where the naira goes.
type Receive struct {
	TransactionID string
	Partner       string
	SenderID      string
	ReceiverID    string
	Asset         string
	AmountIn      string
	AmountOut     string
	FeeTotal      string
	FeeAsset      string
	QuoteID       string
	BankCode      string
	AccountNumber string
	AccountName   string
	StellarMemo   string
	Requested     bool
	PayoutRef     string
	PayoutStatus  string
	Reconcile     string
	ReconcileNote string
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

var (
	ErrNotFound = errors.New("SEP-31 record not found")
	ErrExists   = errors.New("SEP-31 record already exists")
)

type Store interface {
	Create(ctx context.Context, r *Receive) error
	Get(ctx context.Context, txID string) (*Receive, error)
	Update(ctx context.Context, r *Receive) error
	FindByStellarMemo(ctx context.Context, memo string) (*Receive, error)
}

type document struct {
	TransactionID string    `bson:"_id"`
	Partner       string    `bson:"partner"`
	SenderID      string    `bson:"sender_id"`
	ReceiverID    string    `bson:"receiver_id"`
	Asset         string    `bson:"asset"`
	AmountIn      string    `bson:"amount_in"`
	AmountOut     string    `bson:"amount_out"`
	FeeTotal      string    `bson:"fee_total"`
	FeeAsset      string    `bson:"fee_asset"`
	QuoteID       string    `bson:"quote_id,omitempty"`
	BankCode      string    `bson:"bank_code"`
	Sealed        []byte    `bson:"sealed"`
	StellarMemo   string    `bson:"stellar_memo"`
	Requested     bool      `bson:"requested"`
	PayoutRef     string    `bson:"payout_ref,omitempty"`
	PayoutStatus  string    `bson:"payout_status,omitempty"`
	Reconcile     string    `bson:"reconcile,omitempty"`
	ReconcileNote string    `bson:"reconcile_note,omitempty"`
	CreatedAt     time.Time `bson:"created_at"`
	UpdatedAt     time.Time `bson:"updated_at"`
}

type bankDetails struct {
	AccountNumber string `json:"account_number"`
	AccountName   string `json:"account_name"`
}

// MongoStore keeps SEP-31 records in sep31_transactions, with the receiver's
// bank account encrypted. The memo is unique, so two transactions can never
// share one.
type MongoStore struct {
	coll *mongo.Collection
	box  *secure.Box
}

func NewMongoStore(ctx context.Context, db *mongo.Database, box *secure.Box) (*MongoStore, error) {
	coll := db.Collection("sep31_transactions")
	_, err := coll.Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys: bson.D{{Key: "stellar_memo", Value: 1}}, Options: options.Index().SetUnique(true),
	})
	if err != nil {
		return nil, err
	}
	return &MongoStore{coll: coll, box: box}, nil
}

func (s *MongoStore) Create(ctx context.Context, r *Receive) error {
	doc, err := s.toDoc(r)
	if err != nil {
		return err
	}
	_, err = s.coll.InsertOne(ctx, doc)
	if mongo.IsDuplicateKeyError(err) {
		return ErrExists
	}
	return err
}

func (s *MongoStore) Get(ctx context.Context, txID string) (*Receive, error) {
	return s.findOne(ctx, bson.M{"_id": txID})
}

func (s *MongoStore) FindByStellarMemo(ctx context.Context, memo string) (*Receive, error) {
	return s.findOne(ctx, bson.M{"stellar_memo": memo})
}

func (s *MongoStore) Update(ctx context.Context, r *Receive) error {
	doc, err := s.toDoc(r)
	if err != nil {
		return err
	}
	res, err := s.coll.ReplaceOne(ctx, bson.M{"_id": r.TransactionID}, doc)
	if err != nil {
		return err
	}
	if res.MatchedCount == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *MongoStore) findOne(ctx context.Context, filter bson.M) (*Receive, error) {
	var d document
	err := s.coll.FindOne(ctx, filter).Decode(&d)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	plain, err := s.box.Open(d.Sealed, []byte(d.TransactionID))
	if err != nil {
		return nil, err
	}
	var bank bankDetails
	if err := json.Unmarshal(plain, &bank); err != nil {
		return nil, err
	}
	return &Receive{
		TransactionID: d.TransactionID, Partner: d.Partner, SenderID: d.SenderID, ReceiverID: d.ReceiverID,
		Asset: d.Asset, AmountIn: d.AmountIn, AmountOut: d.AmountOut, FeeTotal: d.FeeTotal, FeeAsset: d.FeeAsset,
		QuoteID: d.QuoteID, BankCode: d.BankCode, AccountNumber: bank.AccountNumber, AccountName: bank.AccountName,
		StellarMemo: d.StellarMemo, Requested: d.Requested, PayoutRef: d.PayoutRef, PayoutStatus: d.PayoutStatus,
		Reconcile: d.Reconcile, ReconcileNote: d.ReconcileNote, CreatedAt: d.CreatedAt, UpdatedAt: d.UpdatedAt,
	}, nil
}

func (s *MongoStore) toDoc(r *Receive) (*document, error) {
	plain, err := json.Marshal(bankDetails{AccountNumber: r.AccountNumber, AccountName: r.AccountName})
	if err != nil {
		return nil, err
	}
	sealed, err := s.box.Seal(plain, []byte(r.TransactionID))
	if err != nil {
		return nil, err
	}
	return &document{
		TransactionID: r.TransactionID, Partner: r.Partner, SenderID: r.SenderID, ReceiverID: r.ReceiverID,
		Asset: r.Asset, AmountIn: r.AmountIn, AmountOut: r.AmountOut, FeeTotal: r.FeeTotal, FeeAsset: r.FeeAsset,
		QuoteID: r.QuoteID, BankCode: r.BankCode, Sealed: sealed, StellarMemo: r.StellarMemo, Requested: r.Requested,
		PayoutRef: r.PayoutRef, PayoutStatus: r.PayoutStatus, Reconcile: r.Reconcile, ReconcileNote: r.ReconcileNote,
		CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
	}, nil
}

// MemStore keeps records in memory, for tests.
type MemStore struct {
	mu sync.Mutex
	M  map[string]Receive
}

func NewMemStore() *MemStore { return &MemStore{M: map[string]Receive{}} }

func (s *MemStore) Create(_ context.Context, r *Receive) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.M[r.TransactionID]; ok {
		return ErrExists
	}
	for _, o := range s.M {
		if o.StellarMemo == r.StellarMemo {
			return ErrExists
		}
	}
	s.M[r.TransactionID] = *r
	return nil
}

func (s *MemStore) Get(_ context.Context, txID string) (*Receive, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.M[txID]
	if !ok {
		return nil, ErrNotFound
	}
	return &r, nil
}

func (s *MemStore) Update(_ context.Context, r *Receive) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.M[r.TransactionID]; !ok {
		return ErrNotFound
	}
	s.M[r.TransactionID] = *r
	return nil
}

func (s *MemStore) FindByStellarMemo(_ context.Context, memo string) (*Receive, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.M {
		if r.StellarMemo == memo {
			cp := r
			return &cp, nil
		}
	}
	return nil, ErrNotFound
}
