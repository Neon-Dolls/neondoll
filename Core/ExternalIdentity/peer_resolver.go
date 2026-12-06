package externalidentity

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/Neon-Dolls/neondoll/Core/Peer"
)

type PeerRegistry interface {
	Observe(context.Context, peer.TransportEvidence) error
	Resolve(context.Context, peer.TransportEvidence, string, peer.Assurance) (peer.Resolution, error)
	Identity(context.Context, peer.ID) (peer.Identity, error)
	Identities(context.Context) ([]peer.Identity, error)
	Bindings(context.Context, peer.ID) ([]peer.Binding, error)
}

// PeerResolver composes canonical Core 6 Peer bindings with the immutable
// Core 5 compatibility directory. Durable Peer recognition takes precedence;
// an unknown identity may still resolve through legacy configuration without
// creating a Peer or Primary allegiance.
type PeerResolver struct {
	peers  PeerRegistry
	legacy PrincipalDirectory
	clock  func() time.Time
}

func NewPeerResolver(peers PeerRegistry, legacy PrincipalDirectory) (*PeerResolver, error) {
	if peers == nil || legacy == nil {
		return nil, ErrInvalidIdentity
	}
	return &PeerResolver{peers: peers, legacy: legacy, clock: func() time.Time { return time.Now().UTC() }}, nil
}

func (r *PeerResolver) Resolve(ctx context.Context, presented PresentedIdentity) (Principal, error) {
	key, err := validatedKey(presented.Identity)
	if err != nil {
		return Principal{}, err
	}
	evidence := r.evidence(key)
	if err := r.peers.Observe(ctx, evidence); err != nil {
		return Principal{}, err
	}
	resolution, err := r.peers.Resolve(ctx, evidence, peer.ScopeConversation, peer.AssuranceAccount)
	if err != nil {
		return Principal{}, err
	}
	if resolution.Status == peer.ResolutionVerified {
		if _, legacyErr := r.legacy.LookupPrincipal(ctx, PrincipalID(resolution.PeerID)); legacyErr == nil {
			return Principal{}, ErrInvalidMapping
		} else if !errors.Is(legacyErr, ErrUnmapped) {
			return Principal{}, legacyErr
		}
		return Principal{ID: PrincipalID(resolution.PeerID), Authority: AuthorityPeer}, nil
	}
	return r.legacy.Resolve(ctx, presented)
}

func (r *PeerResolver) LookupPrincipal(ctx context.Context, id PrincipalID) (Principal, error) {
	if _, err := r.peers.Identity(ctx, peer.ID(id)); err == nil {
		if _, legacyErr := r.legacy.LookupPrincipal(ctx, id); legacyErr == nil {
			return Principal{}, ErrInvalidMapping
		} else if !errors.Is(legacyErr, ErrUnmapped) {
			return Principal{}, legacyErr
		}
		bindings, bindErr := r.peers.Bindings(ctx, peer.ID(id))
		if bindErr != nil {
			return Principal{}, bindErr
		}
		for _, binding := range bindings {
			if binding.AuthorizesEvidence(r.clock(), peer.ScopeConversation, peer.AssuranceAccount) {
				return Principal{ID: id, Authority: AuthorityPeer}, nil
			}
		}
		return Principal{}, ErrUnmapped
	} else if !errors.Is(err, peer.ErrIdentityNotFound) {
		return Principal{}, err
	}
	return r.legacy.LookupPrincipal(ctx, id)
}

func (r *PeerResolver) ListPrincipals(ctx context.Context) ([]PrincipalRecord, error) {
	legacy, err := r.legacy.ListPrincipals(ctx)
	if err != nil {
		return nil, err
	}
	byID := make(map[PrincipalID]PrincipalRecord, len(legacy))
	for _, record := range legacy {
		byID[record.Principal.ID] = record
	}
	identities, err := r.peers.Identities(ctx)
	if err != nil {
		return nil, err
	}
	for _, identity := range identities {
		if _, collision := byID[PrincipalID(identity.ID)]; collision {
			return nil, ErrInvalidMapping
		}
		bindings, bindErr := r.peers.Bindings(ctx, identity.ID)
		if bindErr != nil {
			return nil, bindErr
		}
		record := PrincipalRecord{Principal: Principal{ID: PrincipalID(identity.ID), Authority: AuthorityPeer}}
		for _, binding := range bindings {
			if !binding.AuthorizesEvidence(r.clock(), peer.ScopeConversation, peer.AssuranceAccount) {
				continue
			}
			record.Identities = append(record.Identities, Identity{GatewayInstanceID: GatewayInstanceID(binding.Evidence.GatewayInstance), Platform: binding.Evidence.AccountNamespace, SubjectID: binding.Evidence.AccountSubject})
		}
		byID[record.Principal.ID] = record
	}
	result := make([]PrincipalRecord, 0, len(byID))
	for _, record := range byID {
		result = append(result, record)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Principal.ID < result[j].Principal.ID })
	return result, nil
}

func (r *PeerResolver) evidence(key identityKey) peer.TransportEvidence {
	canonical := strings.Join([]string{string(key.gateway), key.platform, key.subject}, "\x00")
	digest := sha256.Sum256([]byte(canonical))
	return peer.TransportEvidence{EvidenceID: "gateway-account:" + hex.EncodeToString(digest[:]), GatewayInstance: string(key.gateway), Transport: "gateway", AccountNamespace: key.platform, AccountSubject: key.subject, Method: "trusted_gateway_account", AuthenticatedAt: r.clock()}
}

var _ PrincipalDirectory = (*PeerResolver)(nil)
