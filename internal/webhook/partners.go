package webhook

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"aidmedium/stellar-anchor/internal/audit"
	"aidmedium/stellar-anchor/internal/auth"
	"aidmedium/stellar-anchor/internal/secure"

	"github.com/google/uuid"
	"github.com/rs/zerolog/log"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// Partner is a SEP-31 sending partner with a webhook URL. It is keyed on the
// Stellar account it signs in with over SEP-10.
type Partner struct {
	ID        string
	Account   string
	URL       string
	Sealed    []byte
	CreatedAt time.Time
	UpdatedAt time.Time
}

type PartnerStore interface {
	ByAccount(ctx context.Context, account string) (*Partner, error)
	Get(ctx context.Context, id string) (*Partner, error)
	Save(ctx context.Context, p *Partner) error
}

// Partners registers partner webhooks and keeps their secrets encrypted.
type Partners struct {
	store PartnerStore
	box   *secure.Box
	audit audit.Logger
	// allowHTTP permits plain http URLs, for tests only.
	allowHTTP bool
	now       func() time.Time
}

func NewPartners(store PartnerStore, box *secure.Box, auditLog audit.Logger) *Partners {
	return &Partners{store: store, box: box, audit: auditLog, now: time.Now}
}

func (p *Partners) ByAccount(ctx context.Context, account string) (*Partner, error) {
	if account == "" {
		return nil, ErrNotFound
	}
	return p.store.ByAccount(ctx, account)
}

func (p *Partners) Secret(ctx context.Context, id string) (string, error) {
	pt, err := p.store.Get(ctx, id)
	if err != nil {
		return "", err
	}
	plain, err := p.box.Open(pt.Sealed, []byte(pt.ID))
	if err != nil {
		return "", err
	}
	return string(plain), nil
}

// Register sets the account's webhook URL and issues a new secret, shown once.
func (p *Partners) Register(ctx context.Context, account, rawURL string) (*Partner, string, error) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" || (u.Scheme != "https" && !(p.allowHTTP && u.Scheme == "http")) || u.User != nil {
		return nil, "", &UserError{"url must be an https URL"}
	}
	pt, err := p.store.ByAccount(ctx, account)
	now := p.now().UTC()
	switch {
	case errors.Is(err, ErrNotFound):
		pt = &Partner{ID: uuid.NewString(), Account: account, CreatedAt: now}
	case err != nil:
		return nil, "", err
	}
	secret, err := randomSecret()
	if err != nil {
		return nil, "", err
	}
	if pt.Sealed, err = p.box.Seal([]byte(secret), []byte(pt.ID)); err != nil {
		return nil, "", err
	}
	pt.URL, pt.UpdatedAt = u.String(), now
	if err := p.store.Save(ctx, pt); err != nil {
		return nil, "", err
	}
	p.audit.Record(ctx, audit.Entry{Action: "partner.webhook_registered", Detail: map[string]string{"partner_id": pt.ID, "account": account, "url": pt.URL}})
	return pt, secret, nil
}

type UserError struct{ Msg string }

func (e *UserError) Error() string { return e.Msg }

// RegisterHandler lets a partner set its webhook URL itself. The partner
// proves it controls its account with the SEP-10 token SAP issued it.
func RegisterHandler(partners *Partners, sep10Secret string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		account, err := auth.ParseSep10(token, sep10Secret)
		if !ok || err != nil {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "sign in with SEP-10 and send the token as a Bearer token"})
			return
		}
		var body struct {
			URL string `json:"url"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 8<<10)).Decode(&body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "body must be JSON with a url"})
			return
		}
		pt, secret, err := partners.Register(r.Context(), account, body.URL)
		var uerr *UserError
		switch {
		case errors.As(err, &uerr):
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": uerr.Msg})
			return
		case err != nil:
			log.Error().Err(err).Msg("webhook: failed to register partner")
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"partner_id": pt.ID, "account": pt.Account, "url": pt.URL, "secret": secret})
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

type partnerDoc struct {
	ID        string    `bson:"_id"`
	Account   string    `bson:"account"`
	URL       string    `bson:"url"`
	Sealed    []byte    `bson:"sealed_secret"`
	CreatedAt time.Time `bson:"created_at"`
	UpdatedAt time.Time `bson:"updated_at"`
}

type MongoPartners struct{ coll *mongo.Collection }

func NewMongoPartners(ctx context.Context, db *mongo.Database) (*MongoPartners, error) {
	coll := db.Collection("partners")
	_, err := coll.Indexes().CreateOne(ctx, mongo.IndexModel{Keys: bson.D{{Key: "account", Value: 1}}, Options: options.Index().SetUnique(true)})
	if err != nil {
		return nil, err
	}
	return &MongoPartners{coll: coll}, nil
}

func (s *MongoPartners) find(ctx context.Context, filter bson.M) (*Partner, error) {
	var d partnerDoc
	err := s.coll.FindOne(ctx, filter).Decode(&d)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	p := Partner(d)
	return &p, nil
}

func (s *MongoPartners) ByAccount(ctx context.Context, account string) (*Partner, error) {
	return s.find(ctx, bson.M{"account": account})
}

func (s *MongoPartners) Get(ctx context.Context, id string) (*Partner, error) {
	return s.find(ctx, bson.M{"_id": id})
}

func (s *MongoPartners) Save(ctx context.Context, p *Partner) error {
	_, err := s.coll.ReplaceOne(ctx, bson.M{"_id": p.ID}, partnerDoc(*p), options.Replace().SetUpsert(true))
	return err
}

// MemPartners keeps partners in memory, for tests.
type MemPartners struct {
	mu sync.Mutex
	M  map[string]Partner
}

func NewMemPartners() *MemPartners { return &MemPartners{M: map[string]Partner{}} }

func (s *MemPartners) ByAccount(_ context.Context, account string) (*Partner, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range s.M {
		if p.Account == account {
			cp := p
			return &cp, nil
		}
	}
	return nil, ErrNotFound
}

func (s *MemPartners) Get(_ context.Context, id string) (*Partner, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.M[id]
	if !ok {
		return nil, ErrNotFound
	}
	return &p, nil
}

func (s *MemPartners) Save(_ context.Context, p *Partner) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.M[p.ID] = *p
	return nil
}
