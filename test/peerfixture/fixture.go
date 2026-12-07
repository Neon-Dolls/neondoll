package peerfixture

import (
	"context"
	"fmt"
	"time"

	externalidentity "github.com/Neon-Dolls/neondoll/Core/ExternalIdentity"
	peer "github.com/Neon-Dolls/neondoll/Core/Peer"
	persistence "github.com/Neon-Dolls/neondoll/Core/Persistence"
	sessionevent "github.com/Neon-Dolls/neondoll/Core/SessionEvent"
	dollstate "github.com/Neon-Dolls/neondoll/DollState"
)

type Binding struct {
	PeerID, BindingID, Gateway, Platform, Subject string
	Protected                                     bool
}

func TransitionalAuthority(ctx context.Context, service *peer.Service, peerID string) (sessionevent.TransitionalOwnerAuthority, error) {
	return sessionevent.NewTransitionalOwnerAuthority(ctx, peerID, service)
}

func New(ctx context.Context, store persistence.Store, dollID string, bindings ...Binding) (*externalidentity.PeerResolver, *peer.Service, error) {
	if _, err := store.LoadDoll(ctx, dollID); err != nil {
		state := dollstate.NewDollState()
		state.Identity = dollstate.Identity{DollID: dollID, CanonicalName: dollID}
		if err := store.SaveDoll(ctx, &state); err != nil {
			return nil, nil, err
		}
	}
	protected := make([]peer.ID, 0)
	for _, spec := range bindings {
		if spec.Protected {
			protected = append(protected, peer.ID(spec.PeerID))
		}
	}
	options := []peer.ServiceOption{}
	if len(protected) > 0 {
		options = append(options, peer.WithProtectedIdentity(protected...))
	}
	service, err := peer.NewService(store.(peer.Store), dollID, options...)
	if err != nil {
		return nil, nil, err
	}
	created := map[string]bool{}
	for _, spec := range bindings {
		evidence, observeErr := service.ObserveGateway(ctx, spec.Gateway, spec.Platform, spec.Subject, time.Now().UTC())
		if observeErr != nil {
			return nil, nil, observeErr
		}
		request := peer.BindingRequest{BindingID: spec.BindingID, PeerID: peer.ID(spec.PeerID), EvidenceID: evidence.EvidenceID}
		if !created[spec.PeerID] {
			identity := peer.Identity{SchemaVersion: peer.SchemaVersion, ID: peer.ID(spec.PeerID), CreatedAt: time.Now().UTC()}
			var establishErr error
			if spec.Protected {
				_, establishErr = service.EstablishProtected(ctx, identity, request)
			} else {
				_, establishErr = service.Establish(ctx, identity, request)
			}
			if establishErr != nil {
				return nil, nil, fmt.Errorf("establish %s: %w", spec.PeerID, establishErr)
			}
			created[spec.PeerID] = true
		} else {
			var bindErr error
			if spec.Protected {
				_, bindErr = service.BindProtected(ctx, request)
			} else {
				_, bindErr = service.Bind(ctx, request)
			}
			if bindErr != nil {
				return nil, nil, fmt.Errorf("bind %s: %w", spec.PeerID, bindErr)
			}
		}
	}
	resolver, err := externalidentity.NewPeerResolver(service)
	return resolver, service, err
}
