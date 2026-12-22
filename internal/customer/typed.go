package customer

import (
	"context"
	"errors"

	"aidmedium/stellar-anchor/internal/audit"

	"github.com/google/uuid"
)

// SEP-31 customer types. A sender is the partner's own customer; a receiver
// is the Nigerian recipient, who is paid and so passes the same Dojah check as
// a withdrawal customer.
const (
	TypeSep31Sender   = "sep31-sender"
	TypeSep31Receiver = "sep31-receiver"
)

type profile struct {
	required []string
	optional []string
	verify   bool
}

var profiles = map[string]profile{
	TypeSep31Sender: {
		required: []string{"first_name", "last_name"},
		optional: []string{"email_address", "mobile_number"},
	},
	TypeSep31Receiver: {
		required: append(append([]string{}, identityFields...), "bank_account_number", "bank_number"),
		optional: []string{"email_address", "mobile_number"},
		verify:   true,
	},
}

// Typed reports whether t is a SEP-31 customer type. Any other type, or none,
// is handled exactly as before Tranche 2.
func Typed(t string) bool {
	_, ok := profiles[t]
	return ok
}

// SetTypedStore enables SEP-31 customer types, kept apart from withdrawal
// customers.
func (s *Service) SetTypedStore(store Store) { s.typed = store }

var errTypesOff = invalid("SEP-31 customer types are not enabled")

func (s *Service) getTyped(ctx context.Context, q Query, typ string) (*Response, error) {
	if s.typed == nil {
		return nil, errTypesOff
	}
	pr := profiles[typ]
	var (
		c   *Customer
		err error
	)
	if q.ID == "" {
		// SAP checks a new customer's ownership by looking it up by account,
		// memo and type, and expects the id the PUT just returned.
		c, err = s.typed.Latest(ctx, q.Account, q.Memo, typ)
		if errors.Is(err, ErrNotFound) {
			return &Response{Status: StatusNeedsInfo, Fields: specs(pr, nil)}, nil
		}
	} else {
		c, err = s.findTyped(ctx, q.ID, q.Account)
	}
	if err != nil {
		return nil, err
	}
	if c.KYCPending {
		s.settleTyped(ctx, c)
		if err := s.typed.Save(ctx, c); err != nil {
			return nil, err
		}
	}
	return describeTyped(c), nil
}

// putTyped creates a new SEP-31 customer for every request without an id, so
// a partner's receivers never overwrite each other.
func (s *Service) putTyped(ctx context.Context, req PutRequest, typ string) (*Response, error) {
	if s.typed == nil {
		return nil, errTypesOff
	}
	if err := validate(req.Fields); err != nil {
		return nil, err
	}
	var c *Customer
	if req.ID != "" {
		var err error
		if c, err = s.findTyped(ctx, req.ID, req.Account); err != nil {
			return nil, err
		}
		if c.Type != typ {
			return nil, invalid("customer %s is a %s, not a %s", c.ID, c.Type, typ)
		}
	} else {
		if req.Account == "" {
			return nil, invalid("account is required")
		}
		c = &Customer{ID: uuid.NewString(), Account: req.Account, Memo: req.Memo, Type: typ, Fields: map[string]string{}, CreatedAt: s.now().UTC()}
		s.audit.Record(ctx, audit.Entry{Action: "customer.created", CustomerID: c.ID, Detail: map[string]string{"type": typ}})
	}
	pr := profiles[typ]
	for _, name := range append(append([]string{}, pr.required...), pr.optional...) {
		if v := req.Fields[name]; v != "" {
			c.Fields[name] = v
		}
	}
	s.settleTyped(ctx, c)
	c.UpdatedAt = s.now().UTC()
	if err := s.typed.Save(ctx, c); err != nil {
		return nil, err
	}
	s.audit.Record(ctx, audit.Entry{Action: "customer.updated", CustomerID: c.ID, Detail: map[string]string{"status": c.Status, "type": typ}})
	return &Response{ID: c.ID, Status: c.Status}, nil
}

// GetTyped returns a stored SEP-31 customer by id, for payouts.
func (s *Service) GetTyped(ctx context.Context, id string) (*Customer, error) {
	if s.typed == nil {
		return nil, ErrNotFound
	}
	return s.typed.Get(ctx, id)
}

func (s *Service) findTyped(ctx context.Context, id, account string) (*Customer, error) {
	c, err := s.typed.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if account != "" && c.Account != account {
		return nil, ErrNotFound
	}
	return c, nil
}

func (s *Service) settleTyped(ctx context.Context, c *Customer) {
	pr := profiles[c.Type]
	switch {
	case !hasAll(c.Fields, pr.required):
		c.Status, c.Message, c.KYCPending = StatusNeedsInfo, "", false
	case !pr.verify:
		c.Status, c.Message = StatusAccepted, ""
	case identityChanged(c) || c.KYCPending:
		s.verify(ctx, c)
	case c.Status == StatusNeedsInfo:
		c.Status = StatusAccepted
	}
}

func specs(pr profile, have map[string]string) map[string]FieldSpec {
	out := map[string]FieldSpec{}
	for _, f := range fieldList {
		for _, name := range pr.required {
			if f.name == name && have[name] == "" {
				out[name] = f.spec
			}
		}
		for _, name := range pr.optional {
			if f.name == name && have[name] == "" {
				spec := f.spec
				spec.Optional = true
				out[name] = spec
			}
		}
	}
	return out
}

func describeTyped(c *Customer) *Response {
	pr := profiles[c.Type]
	resp := &Response{ID: c.ID, Status: c.Status, Message: c.Message, Fields: specs(pr, c.Fields), ProvidedFields: map[string]ProvidedField{}}
	fieldStatus := StatusProcessing
	if c.Status == StatusAccepted || c.Status == StatusRejected {
		fieldStatus = c.Status
	}
	for _, f := range fieldList {
		if c.Fields[f.name] != "" {
			resp.ProvidedFields[f.name] = ProvidedField{FieldSpec: f.spec, Status: fieldStatus}
		}
	}
	return resp
}

// deleteTyped removes a SEP-31 customer. It reports whether one was found.
func (s *Service) deleteTyped(ctx context.Context, id string) (bool, error) {
	if s.typed == nil {
		return false, nil
	}
	err := s.typed.Delete(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}
