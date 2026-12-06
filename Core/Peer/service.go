package peer

import (
	"context"
	"errors"
	"strings"
	"time"
)

// Store is the durable, Doll-scoped persistence boundary for recognized Peer
// identities. Identity state is canonical Core state, not Memory Provider data.
type Store interface {
	CreatePeerIdentity(context.Context, string, Identity) error
	CreatePeerIdentityWithBinding(context.Context, string, Identity, Binding) error
	LoadPeerIdentity(context.Context, string, ID) (Identity, error)
	ListPeerIdentities(context.Context, string) ([]Identity, error)
	CreatePeerBinding(context.Context, string, Binding) error
	LoadPeerBinding(context.Context, string, string) (Binding, error)
	ListPeerBindings(context.Context, string, ID) ([]Binding, error)
	ResolvePeerBinding(context.Context, string, TransportEvidence) (Binding, error)
	RevokePeerBinding(context.Context, string, string, time.Time) (bool, error)
	RecordPeerEvidence(context.Context, string, TransportEvidence) error
	ListPeerEvidence(context.Context, string) ([]TransportEvidence, error)
}

// Observe durably records evidence established by a trusted boundary. It does
// not recognize a Peer or create a relationship.
func (s *Service) Observe(ctx context.Context, evidence TransportEvidence) error {
	if s == nil || validateEvidence(evidence) != nil {
		return ErrInvalidIdentity
	}
	return s.store.RecordPeerEvidence(ctx, s.dollID, evidence)
}

func (s *Service) Evidence(ctx context.Context) ([]TransportEvidence, error) {
	if s == nil {
		return nil, ErrInvalidIdentity
	}
	return s.store.ListPeerEvidence(ctx, s.dollID)
}

// Service activates the portable identity contracts for one Doll. It owns no
// relationship or authority state and does not infer identities from claims.
type Service struct {
	store  Store
	dollID string
	clock  func() time.Time
}

func NewService(store Store, dollID string) (*Service, error) {
	if store == nil || strings.TrimSpace(dollID) == "" {
		return nil, ErrInvalidIdentity
	}
	return &Service{store: store, dollID: strings.TrimSpace(dollID), clock: func() time.Time { return time.Now().UTC() }}, nil
}

func (s *Service) Create(ctx context.Context, identity Identity) error {
	if s == nil || identity.Validate() != nil {
		return ErrInvalidIdentity
	}
	return s.store.CreatePeerIdentity(ctx, s.dollID, identity)
}

// Establish atomically publishes a new identity and its first verified
// binding. A failed write cannot expose either half of the operation.
func (s *Service) Establish(ctx context.Context, identity Identity, binding Binding) error {
	if s == nil || identity.Validate() != nil || binding.Validate() != nil || identity.ID != binding.PeerID {
		return ErrInvalidIdentity
	}
	return s.store.CreatePeerIdentityWithBinding(ctx, s.dollID, identity, binding)
}

func (s *Service) Bind(ctx context.Context, binding Binding) error {
	if s == nil || binding.Validate() != nil {
		return ErrInvalidIdentity
	}
	return s.store.CreatePeerBinding(ctx, s.dollID, binding)
}

func (s *Service) Revoke(ctx context.Context, bindingID string, at time.Time) error {
	if s == nil || strings.TrimSpace(bindingID) == "" || at.IsZero() {
		return ErrInvalidIdentity
	}
	changed, err := s.store.RevokePeerBinding(ctx, s.dollID, bindingID, at.UTC())
	if err != nil {
		return err
	}
	if !changed {
		return ErrIdentityNotFound
	}
	return nil
}

func (s *Service) Identity(ctx context.Context, id ID) (Identity, error) {
	if s == nil || !validID(id) {
		return Identity{}, ErrInvalidIdentity
	}
	return s.store.LoadPeerIdentity(ctx, s.dollID, id)
}

func (s *Service) Identities(ctx context.Context) ([]Identity, error) {
	if s == nil {
		return nil, ErrInvalidIdentity
	}
	return s.store.ListPeerIdentities(ctx, s.dollID)
}

func (s *Service) Bindings(ctx context.Context, id ID) ([]Binding, error) {
	if s == nil || !validID(id) {
		return nil, ErrInvalidIdentity
	}
	return s.store.ListPeerBindings(ctx, s.dollID, id)
}

// Resolve recognizes only exact authenticated transport evidence. Payload
// claims are intentionally absent from this API.
func (s *Service) Resolve(ctx context.Context, evidence TransportEvidence, scope string, assurance Assurance) (Resolution, error) {
	if s == nil || validateEvidence(evidence) != nil || strings.TrimSpace(scope) == "" {
		return Resolution{}, ErrInvalidIdentity
	}
	binding, err := s.store.ResolvePeerBinding(ctx, s.dollID, evidence)
	if errors.Is(err, ErrIdentityNotFound) {
		return Resolution{Status: ResolutionUnknown, Evidence: evidence}, nil
	}
	if err != nil {
		return Resolution{}, err
	}
	now := s.clock()
	if !binding.AuthorizesEvidence(now, scope, assurance) {
		return Resolution{Status: ResolutionUnknown, Evidence: evidence}, nil
	}
	return Resolution{Status: ResolutionVerified, PeerID: binding.PeerID, Evidence: binding.Evidence, Binding: &binding}, nil
}

func validateEvidence(e TransportEvidence) error {
	if strings.TrimSpace(e.EvidenceID) == "" || strings.TrimSpace(e.Transport) == "" || strings.TrimSpace(e.Method) == "" || e.AuthenticatedAt.IsZero() {
		return ErrInvalidIdentity
	}
	if e.FreshUntil != nil && !e.FreshUntil.After(e.AuthenticatedAt) {
		return ErrInvalidIdentity
	}
	return nil
}
