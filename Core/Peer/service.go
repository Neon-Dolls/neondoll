package peer

import (
	"context"
	"errors"
	"strings"
	"time"
)

type Store interface {
	CreatePeerIdentity(context.Context, string, Identity) error
	CreatePeerIdentityWithBinding(context.Context, string, Identity, Binding) error
	LoadPeerIdentity(context.Context, string, ID) (Identity, error)
	ListPeerIdentities(context.Context, string) ([]Identity, error)
	CreatePeerBinding(context.Context, string, Binding) error
	LoadPeerBinding(context.Context, string, string) (Binding, error)
	ListPeerBindings(context.Context, string, ID) ([]Binding, error)
	ResolvePeerBinding(context.Context, string, TransportEvidence) (Binding, error)
	LoadPeerBindingAssociation(context.Context, string, TransportEvidence) (Binding, error)
	RevokePeerBinding(context.Context, string, string, time.Time) (bool, error)
	RecordPeerEvidence(context.Context, string, TransportEvidence) (TransportEvidence, error)
	LoadPeerEvidence(context.Context, string, string) (TransportEvidence, error)
	ListPeerEvidence(context.Context, string) ([]TransportEvidence, error)
	RecognizePeer(context.Context, string, Identity, Binding, Relationship, *RelationshipDescription) error
	EstablishPeerRelationship(context.Context, string, Relationship, *RelationshipDescription, uint64) (Relationship, *RelationshipDescription, bool, error)
	LoadPeerRelationship(context.Context, string, ID) (Relationship, *RelationshipDescription, error)
	ListPeerRelationships(context.Context, string, RelationshipQuery) ([]RelationshipSummary, error)
	ReplacePeerRelationshipDescription(context.Context, string, ID, uint64, RelationshipDescription) (Relationship, RelationshipDescription, bool, error)
	EndPeerRelationship(context.Context, string, ID, uint64, time.Time) (Relationship, bool, error)
	LoadPrimaryState(context.Context, string) (PrimaryState, error)
	ListPrimaryEvents(context.Context, string) ([]PrimaryEvent, error)
	ApplyPrimaryEvent(context.Context, string, PrimaryEvent, string) (PrimaryState, error)
}

type Service struct {
	store                 Store
	dollID                string
	clock                 func() time.Time
	protected             map[ID]struct{}
	maxRelationshipTokens int
	credentialKey         []byte
}

func WithCredentialKey(key []byte) ServiceOption {
	return func(service *Service) error {
		if len(key) != 32 {
			return ErrInvalidCredential
		}
		service.credentialKey = append([]byte(nil), key...)
		return nil
	}
}

func WithRelationshipMaxTokens(max int) ServiceOption {
	return func(service *Service) error {
		if max <= 0 {
			return ErrInvalidRelationship
		}
		service.maxRelationshipTokens = max
		return nil
	}
}

type ServiceOption func(*Service) error

func WithClock(clock func() time.Time) ServiceOption {
	return func(service *Service) error {
		if clock == nil {
			return ErrInvalidIdentity
		}
		service.clock = clock
		return nil
	}
}

// WithProtectedIdentity reserves an authority-bearing identity from ordinary
// recognition. Only the explicit protected establishment path may publish or
// extend associations for it.
func WithProtectedIdentity(ids ...ID) ServiceOption {
	return func(service *Service) error {
		for _, id := range ids {
			if !validID(id) {
				return ErrInvalidIdentity
			}
			service.protected[id] = struct{}{}
		}
		return nil
	}
}

type BindingRequest struct {
	BindingID          string
	PeerID             ID
	EvidenceID         string
	DisplayName        string
	Scope              []string
	RequestedAssurance Assurance
}

type RecognitionRequest struct {
	EvidenceID            string
	PeerID                ID
	ExpectedStateRevision *uint64
	DisplayName           string
	InitialDescription    string
	Provenance            string
}

type RelationshipRevisionRequest struct {
	PeerID                ID
	ExpectedStateRevision uint64
	Content               string
	Provenance            string
}

func NewService(store Store, dollID string, options ...ServiceOption) (*Service, error) {
	if store == nil || strings.TrimSpace(dollID) == "" {
		return nil, ErrInvalidIdentity
	}
	service := &Service{store: store, dollID: strings.TrimSpace(dollID), clock: func() time.Time { return time.Now().UTC() }, protected: make(map[ID]struct{}), maxRelationshipTokens: DefaultRelationshipMaxTokens}
	for _, option := range options {
		if option != nil {
			if err := option(service); err != nil {
				return nil, err
			}
		}
	}
	return service, nil
}

func (s *Service) Create(ctx context.Context, identity Identity) error {
	if s == nil || identity.Validate() != nil {
		return ErrInvalidIdentity
	}
	if s.isProtected(identity.ID) {
		return ErrProtectedIdentity
	}
	return s.store.CreatePeerIdentity(ctx, s.dollID, identity)
}

// ObserveGateway is called only from authenticated Gateway ingress. It creates
// a stable evidence reference and refreshes only the latest account-level
// authentication observation; it never changes a Binding or its assurance.
func (s *Service) ObserveGateway(ctx context.Context, gateway, platform, subject string, at time.Time) (TransportEvidence, error) {
	if s == nil || strings.TrimSpace(gateway) == "" || strings.TrimSpace(platform) == "" || strings.TrimSpace(subject) == "" || at.IsZero() {
		return TransportEvidence{}, ErrInvalidIdentity
	}
	at = at.UTC()
	fresh := at.Add(DefaultAccountEvidenceTTL)
	evidence := TransportEvidence{EvidenceID: GatewayEvidenceID(gateway, platform, subject), GatewayInstance: strings.TrimSpace(gateway), Transport: "gateway", AccountNamespace: strings.TrimSpace(platform), AccountSubject: strings.TrimSpace(subject), Method: EvidenceMethodGatewayAccount, AuthenticatedAt: at, FreshUntil: &fresh}
	return s.store.RecordPeerEvidence(ctx, s.dollID, evidence)
}

func (s *Service) Evidence(ctx context.Context) ([]TransportEvidence, error) {
	if s == nil {
		return nil, ErrInvalidIdentity
	}
	return s.store.ListPeerEvidence(ctx, s.dollID)
}

// Establish atomically publishes a new identity and a Binding derived from a
// previously observed trusted evidence record.
func (s *Service) Establish(ctx context.Context, identity Identity, request BindingRequest) (Binding, error) {
	if s == nil || identity.Validate() != nil || identity.ID != request.PeerID {
		return Binding{}, ErrInvalidIdentity
	}
	if s.isProtected(request.PeerID) {
		return Binding{}, ErrProtectedIdentity
	}
	binding, err := s.bindingFromEvidence(ctx, request, VerificationMethodRecognition)
	if err != nil {
		return Binding{}, err
	}
	if err = s.store.CreatePeerIdentityWithBinding(ctx, s.dollID, identity, binding); err != nil {
		return Binding{}, err
	}
	return binding, nil
}

func (s *Service) Bind(ctx context.Context, request BindingRequest) (Binding, error) {
	if s == nil {
		return Binding{}, ErrInvalidIdentity
	}
	if s.isProtected(request.PeerID) {
		return Binding{}, ErrProtectedIdentity
	}
	binding, err := s.bindingFromEvidence(ctx, request, VerificationMethodRecognition)
	if err != nil {
		return Binding{}, err
	}
	if err = s.store.CreatePeerBinding(ctx, s.dollID, binding); err != nil {
		return Binding{}, err
	}
	return binding, nil
}

// EstablishProtected is the explicit trusted composition path for a reserved
// transitional authority identity. It is intentionally not exposed through
// ordinary recognition or cognition.
func (s *Service) EstablishProtected(ctx context.Context, identity Identity, request BindingRequest) (Binding, error) {
	if s == nil || identity.Validate() != nil || identity.ID != request.PeerID || !s.isProtected(request.PeerID) {
		return Binding{}, ErrProtectedIdentity
	}
	binding, err := s.bindingFromEvidence(ctx, request, VerificationMethodProtected)
	if err != nil {
		return Binding{}, err
	}
	if err = s.store.CreatePeerIdentityWithBinding(ctx, s.dollID, identity, binding); err != nil {
		return Binding{}, err
	}
	return binding, nil
}

// BindProtected adds another explicitly trusted account association to an
// already reserved identity.
func (s *Service) BindProtected(ctx context.Context, request BindingRequest) (Binding, error) {
	if s == nil || !s.isProtected(request.PeerID) {
		return Binding{}, ErrProtectedIdentity
	}
	binding, err := s.bindingFromEvidence(ctx, request, VerificationMethodProtected)
	if err != nil {
		return Binding{}, err
	}
	if err = s.store.CreatePeerBinding(ctx, s.dollID, binding); err != nil {
		return Binding{}, err
	}
	return binding, nil
}

func (s *Service) isProtected(id ID) bool {
	_, ok := s.protected[id]
	return ok
}

func (s *Service) bindingFromEvidence(ctx context.Context, request BindingRequest, method string) (Binding, error) {
	if strings.TrimSpace(request.BindingID) == "" || !validID(request.PeerID) || strings.TrimSpace(request.EvidenceID) == "" {
		return Binding{}, ErrInvalidIdentity
	}
	evidence, err := s.store.LoadPeerEvidence(ctx, s.dollID, request.EvidenceID)
	if err != nil {
		return Binding{}, err
	}
	now := s.clock()
	if evidence.Method != EvidenceMethodGatewayAccount || evidence.AuthenticatedAt.After(now) || evidence.FreshUntil == nil || !evidence.FreshUntil.After(now) {
		return Binding{}, ErrInsufficientAssurance
	}
	requested := request.RequestedAssurance
	if requested == "" {
		requested = AssuranceAccount
	}
	if requested != AssuranceAccount {
		return Binding{}, ErrInsufficientAssurance
	}
	scope := request.Scope
	if len(scope) == 0 {
		scope = []string{ScopeConversation}
	}
	if len(scope) != 1 || scope[0] != ScopeConversation {
		return Binding{}, ErrInsufficientAssurance
	}
	binding := Binding{SchemaVersion: SchemaVersion, BindingID: strings.TrimSpace(request.BindingID), PeerID: request.PeerID,
		Claim: Claim{Namespace: evidence.AccountNamespace, Subject: evidence.AccountSubject, DisplayName: strings.TrimSpace(request.DisplayName)}, Evidence: evidence,
		Verification: Verification{Method: method, Scope: scope, Assurance: AssuranceAccount, VerifiedAt: now, Provenance: "observed-evidence:" + evidence.EvidenceID}}
	if err := binding.Validate(); err != nil {
		return Binding{}, err
	}
	return binding, nil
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

// ProtectedBindings exposes only canonically persisted associations created
// through the trusted protected path. It is used by the temporary permission
// authority composition and is not an ordinary recognition operation.
func (s *Service) ProtectedBindings(ctx context.Context, id ID) ([]Binding, error) {
	if s == nil || !s.isProtected(id) {
		return nil, ErrProtectedIdentity
	}
	bindings, err := s.store.ListPeerBindings(ctx, s.dollID, id)
	if err != nil {
		return nil, err
	}
	result := make([]Binding, 0, len(bindings))
	for _, binding := range bindings {
		if binding.Verification.Method == VerificationMethodProtected {
			result = append(result, binding)
		}
	}
	return result, nil
}

func (s *Service) Resolve(ctx context.Context, evidence TransportEvidence, scope string, assurance Assurance) (Resolution, error) {
	if s == nil || validateEvidence(evidence) != nil || strings.TrimSpace(scope) == "" {
		return Resolution{}, ErrInvalidIdentity
	}
	observed, err := s.store.LoadPeerEvidence(ctx, s.dollID, evidence.EvidenceID)
	if errors.Is(err, ErrIdentityNotFound) {
		return Resolution{Status: ResolutionUnknown, Evidence: evidence}, nil
	}
	if err != nil {
		return Resolution{}, err
	}
	if observed.GatewayInstance != evidence.GatewayInstance || observed.Transport != evidence.Transport ||
		observed.AccountNamespace != evidence.AccountNamespace || observed.AccountSubject != evidence.AccountSubject ||
		observed.DeviceID != evidence.DeviceID || observed.Method != evidence.Method || !observed.AuthenticatedAt.Equal(evidence.AuthenticatedAt) {
		return Resolution{Status: ResolutionUnknown, Evidence: evidence}, nil
	}
	binding, err := s.store.ResolvePeerBinding(ctx, s.dollID, observed)
	if errors.Is(err, ErrIdentityNotFound) {
		return Resolution{Status: ResolutionUnknown, Evidence: evidence}, nil
	}
	if err != nil {
		return Resolution{}, err
	}
	if !binding.AuthorizesEvidence(observed, s.clock(), scope, assurance) {
		return Resolution{Status: ResolutionUnknown, Evidence: evidence}, nil
	}
	return Resolution{Status: ResolutionVerified, PeerID: binding.PeerID, Evidence: observed, Binding: &binding}, nil
}

// Recognize is the ordinary Doll-authored recognition boundary. Core allocates
// identity and binding identifiers and derives the association exclusively
// from a current trusted observation. It never accepts caller-selected Peer or
// assurance identities.
func validateEvidence(e TransportEvidence) error {
	if strings.TrimSpace(e.EvidenceID) == "" || strings.TrimSpace(e.Transport) == "" || strings.TrimSpace(e.Method) == "" || e.AuthenticatedAt.IsZero() {
		return ErrInvalidIdentity
	}
	if e.FreshUntil != nil && !e.FreshUntil.After(e.AuthenticatedAt) {
		return ErrInvalidIdentity
	}
	return nil
}
