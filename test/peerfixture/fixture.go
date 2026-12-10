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

func PrimaryAuthority(ctx context.Context, service *peer.Service, peerID string) (sessionevent.PrimaryAuthority, error) {
	state, err := service.Primary(ctx)
	if err != nil || state.PeerID != peer.ID(peerID) {
		return sessionevent.PrimaryAuthority{}, fmt.Errorf("fixture primary %q unavailable: %w", peerID, err)
	}
	return sessionevent.NewPrimaryAuthority(service), nil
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
	service, err := peer.NewService(store.(peer.Store), dollID)
	if err != nil {
		return nil, nil, err
	}
	created := map[string]bool{}
	protectedEvidence := map[string]string{}
	for _, spec := range bindings {
		evidence, observeErr := service.ObserveGateway(ctx, spec.Gateway, spec.Platform, spec.Subject, time.Now().UTC())
		if observeErr != nil {
			return nil, nil, observeErr
		}
		request := peer.BindingRequest{BindingID: spec.BindingID, PeerID: peer.ID(spec.PeerID), EvidenceID: evidence.EvidenceID}
		if spec.Protected && protectedEvidence[spec.PeerID] == "" {
			protectedEvidence[spec.PeerID] = evidence.EvidenceID
		}
		if !created[spec.PeerID] {
			identity := peer.Identity{SchemaVersion: peer.SchemaVersion, ID: peer.ID(spec.PeerID), CreatedAt: time.Now().UTC()}
			var establishErr error
			_, establishErr = service.Establish(ctx, identity, request)
			if establishErr != nil {
				return nil, nil, fmt.Errorf("establish %s: %w", spec.PeerID, establishErr)
			}
			created[spec.PeerID] = true
		} else {
			var bindErr error
			_, bindErr = service.Bind(ctx, request)
			if bindErr != nil {
				return nil, nil, fmt.Errorf("bind %s: %w", spec.PeerID, bindErr)
			}
		}
	}
	if len(protected) > 0 {
		id := protected[0]
		if _, _, _, err = service.Recognize(ctx, peer.RecognitionRequest{EvidenceID: protectedEvidence[string(id)], Provenance: "test-fixture-primary"}); err != nil {
			return nil, nil, err
		}
		now := time.Now().UTC()
		event := peer.PrimaryEvent{SchemaVersion: peer.SchemaVersion, EventID: "test-fixture-primary-" + string(id), Type: peer.PrimaryEstablish, At: now, TieBreaker: "test-fixture", ActorKind: peer.ActorPeer, ActorPeerID: id, PeerID: id, Assurance: peer.AssuranceReverified, Provenance: "test-fixture"}
		if _, err = store.(peer.Store).ApplyPrimaryEvent(ctx, dollID, event, ""); err != nil {
			return nil, nil, err
		}
	}
	resolver, err := externalidentity.NewPeerResolver(service)
	return resolver, service, err
}
