package peerfixture

import (
	"context"
	"fmt"
	"time"

	externalidentity "github.com/Neon-Dolls/neondoll/Core/ExternalIdentity"
	peer "github.com/Neon-Dolls/neondoll/Core/Peer"
	persistence "github.com/Neon-Dolls/neondoll/Core/Persistence"
	dollstate "github.com/Neon-Dolls/neondoll/DollState"
)

type Binding struct {
	PeerID, BindingID, Gateway, Platform, Subject string
}

func New(ctx context.Context, store persistence.Store, dollID string, bindings ...Binding) (*externalidentity.PeerResolver, *peer.Service, error) {
	if _, err := store.LoadDoll(ctx, dollID); err != nil {
		state := dollstate.NewDollState()
		state.Identity = dollstate.Identity{DollID: dollID, CanonicalName: dollID}
		if err := store.SaveDoll(ctx, &state); err != nil {
			return nil, nil, err
		}
	}
	service, err := peer.NewService(store.(peer.Store), dollID)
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
			if _, err = service.Establish(ctx, identity, request); err != nil {
				return nil, nil, fmt.Errorf("establish %s: %w", spec.PeerID, err)
			}
			created[spec.PeerID] = true
		} else if _, err = service.Bind(ctx, request); err != nil {
			return nil, nil, fmt.Errorf("bind %s: %w", spec.PeerID, err)
		}
	}
	resolver, err := externalidentity.NewPeerResolver(service)
	return resolver, service, err
}
