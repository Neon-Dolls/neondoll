package externalidentity

import (
	"context"
	"errors"
	"sort"
	"time"

	"github.com/Neon-Dolls/neondoll/Core/Peer"
)

type PeerRegistry interface {
	ObserveGateway(context.Context, string, string, string, time.Time) (peer.TransportEvidence, error)
	Resolve(context.Context, peer.TransportEvidence, string, peer.Assurance) (peer.Resolution, error)
	Identity(context.Context, peer.ID) (peer.Identity, error)
	Identities(context.Context) ([]peer.Identity, error)
	Bindings(context.Context, peer.ID) ([]peer.Binding, error)
}

// PeerResolver is the single production identity resolver. It records trusted
// Gateway observations and resolves only canonical durable Peer bindings.
type PeerResolver struct {
	peers PeerRegistry
	clock func() time.Time
}

type PeerResolverOption func(*PeerResolver) error

func WithClock(clock func() time.Time) PeerResolverOption {
	return func(resolver *PeerResolver) error {
		if clock == nil {
			return ErrInvalidIdentity
		}
		resolver.clock = clock
		return nil
	}
}

func NewPeerResolver(peers PeerRegistry, options ...PeerResolverOption) (*PeerResolver, error) {
	if peers == nil {
		return nil, ErrInvalidIdentity
	}
	resolver := &PeerResolver{peers: peers, clock: func() time.Time { return time.Now().UTC() }}
	for _, option := range options {
		if option != nil {
			if err := option(resolver); err != nil {
				return nil, err
			}
		}
	}
	return resolver, nil
}

func (r *PeerResolver) Resolve(ctx context.Context, presented PresentedIdentity) (Principal, error) {
	principal, _, err := r.ResolveObservation(ctx, presented)
	return principal, err
}

func (r *PeerResolver) ObserveRecovery(ctx context.Context, identity Identity, updateID string) error {
	valid, err := validatedIdentity(identity)
	if err != nil {
		return err
	}
	observer, ok := r.peers.(interface {
		ObserveRecoveryGateway(context.Context, string, string, string, time.Time, string) error
	})
	if !ok {
		return errors.New("external identity: recovery observation unavailable")
	}
	return observer.ObserveRecoveryGateway(ctx, string(valid.GatewayInstanceID), valid.Platform, valid.SubjectID, r.clock(), updateID)
}

func (r *PeerResolver) ResolveObservation(ctx context.Context, presented PresentedIdentity) (Principal, peer.TransportEvidence, error) {
	identity, err := validatedIdentity(presented.Identity)
	if err != nil {
		return Principal{}, peer.TransportEvidence{}, err
	}
	evidence, err := r.peers.ObserveGateway(ctx, string(identity.GatewayInstanceID), identity.Platform, identity.SubjectID, r.clock())
	if err != nil {
		return Principal{}, peer.TransportEvidence{}, err
	}
	resolution, err := r.peers.Resolve(ctx, evidence, peer.ScopeConversation, peer.AssuranceAccount)
	if err != nil {
		return Principal{}, evidence, err
	}
	if resolution.Status != peer.ResolutionVerified {
		return Principal{}, evidence, ErrUnmapped
	}
	// This inbound authentication is account-level even when the durable
	// association has historical stronger verification.
	return Principal{ID: PrincipalID(resolution.PeerID), BindingID: resolution.Binding.BindingID, Assurance: peer.AssuranceAccount, Authentication: resolution.Evidence}, evidence, nil
}

func (r *PeerResolver) LookupPrincipal(ctx context.Context, id PrincipalID) (Principal, error) {
	if _, err := r.peers.Identity(ctx, peer.ID(id)); err != nil {
		if errors.Is(err, peer.ErrIdentityNotFound) {
			return Principal{}, ErrUnmapped
		}
		return Principal{}, err
	}
	bindings, err := r.peers.Bindings(ctx, peer.ID(id))
	if err != nil {
		return Principal{}, err
	}
	for _, binding := range bindings {
		if binding.AuthorizesAssociation(r.clock(), peer.ScopeConversation, peer.AssuranceAccount) {
			return Principal{ID: id, BindingID: binding.BindingID, Assurance: binding.Verification.Assurance}, nil
		}
	}
	return Principal{}, ErrUnmapped
}

func (r *PeerResolver) ListPrincipals(ctx context.Context) ([]PrincipalRecord, error) {
	identities, err := r.peers.Identities(ctx)
	if err != nil {
		return nil, err
	}
	result := make([]PrincipalRecord, 0, len(identities))
	for _, identity := range identities {
		bindings, bindErr := r.peers.Bindings(ctx, identity.ID)
		if bindErr != nil {
			return nil, bindErr
		}
		record := PrincipalRecord{Principal: Principal{ID: PrincipalID(identity.ID)}}
		for _, binding := range bindings {
			if !binding.AuthorizesAssociation(r.clock(), peer.ScopeConversation, peer.AssuranceAccount) {
				continue
			}
			if record.Principal.BindingID == "" {
				record.Principal.BindingID = binding.BindingID
				record.Principal.Assurance = binding.Verification.Assurance
			}
			record.Identities = append(record.Identities, Identity{GatewayInstanceID: GatewayInstanceID(binding.Evidence.GatewayInstance), Platform: binding.Evidence.AccountNamespace, SubjectID: binding.Evidence.AccountSubject})
		}
		result = append(result, record)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Principal.ID < result[j].Principal.ID })
	return result, nil
}

// ValidatePrincipal verifies the exact binding attributed by trusted ingress;
// another binding belonging to the same Peer cannot satisfy this check.
func (r *PeerResolver) ValidatePrincipal(ctx context.Context, principal Principal, scope string, assurance peer.Assurance) error {
	if principal.ID == "" || principal.BindingID == "" || principal.Authentication.EvidenceID == "" {
		return ErrUnmapped
	}
	resolution, err := r.peers.Resolve(ctx, principal.Authentication, scope, assurance)
	if err != nil {
		return err
	}
	if resolution.Status == peer.ResolutionVerified && resolution.PeerID == peer.ID(principal.ID) &&
		resolution.Binding != nil && resolution.Binding.BindingID == principal.BindingID {
		return nil
	}
	return ErrUnmapped
}

func (r *PeerResolver) ValidateRoute(ctx context.Context, identity Identity, id PrincipalID, scope string, assurance peer.Assurance) error {
	identity, err := validatedIdentity(identity)
	if err != nil {
		return err
	}
	bindings, err := r.peers.Bindings(ctx, peer.ID(id))
	if err != nil {
		return err
	}
	for _, binding := range bindings {
		if binding.PeerID == peer.ID(id) && binding.Evidence.GatewayInstance == string(identity.GatewayInstanceID) &&
			binding.Evidence.Transport == "gateway" && binding.Evidence.AccountNamespace == identity.Platform &&
			binding.Evidence.AccountSubject == identity.SubjectID && binding.AuthorizesAssociation(r.clock(), scope, assurance) {
			return nil
		}
	}
	return ErrUnmapped
}

var _ PrincipalDirectory = (*PeerResolver)(nil)
