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

func NewPeerResolver(peers PeerRegistry) (*PeerResolver, error) {
	if peers == nil {
		return nil, ErrInvalidIdentity
	}
	return &PeerResolver{peers: peers, clock: func() time.Time { return time.Now().UTC() }}, nil
}

func (r *PeerResolver) Resolve(ctx context.Context, presented PresentedIdentity) (Principal, error) {
	identity, err := validatedIdentity(presented.Identity)
	if err != nil {
		return Principal{}, err
	}
	evidence, err := r.peers.ObserveGateway(ctx, string(identity.GatewayInstanceID), identity.Platform, identity.SubjectID, r.clock())
	if err != nil {
		return Principal{}, err
	}
	resolution, err := r.peers.Resolve(ctx, evidence, peer.ScopeConversation, peer.AssuranceAccount)
	if err != nil {
		return Principal{}, err
	}
	if resolution.Status != peer.ResolutionVerified {
		return Principal{}, ErrUnmapped
	}
	return Principal{ID: PrincipalID(resolution.PeerID), BindingID: resolution.Binding.BindingID, Assurance: resolution.Binding.Verification.Assurance}, nil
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
		if binding.AuthorizesEvidence(r.clock(), peer.ScopeConversation, peer.AssuranceAccount) {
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
			if !binding.AuthorizesEvidence(r.clock(), peer.ScopeConversation, peer.AssuranceAccount) {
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

func (r *PeerResolver) ValidateRoute(ctx context.Context, identity Identity, id PrincipalID, scope string, assurance peer.Assurance) error {
	identity, err := validatedIdentity(identity)
	if err != nil {
		return err
	}
	evidence := peer.TransportEvidence{EvidenceID: peer.GatewayEvidenceID(string(identity.GatewayInstanceID), identity.Platform, identity.SubjectID), GatewayInstance: string(identity.GatewayInstanceID), Transport: "gateway", AccountNamespace: identity.Platform, AccountSubject: identity.SubjectID, Method: peer.EvidenceMethodGatewayAccount, AuthenticatedAt: r.clock()}
	resolution, err := r.peers.Resolve(ctx, evidence, scope, assurance)
	if err != nil {
		return err
	}
	if resolution.Status != peer.ResolutionVerified || resolution.PeerID != peer.ID(id) {
		return ErrUnmapped
	}
	return nil
}

var _ PrincipalDirectory = (*PeerResolver)(nil)
