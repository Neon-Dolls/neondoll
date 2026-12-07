package communication_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	communication "github.com/Neon-Dolls/neondoll/Core/Communication"
	externalidentity "github.com/Neon-Dolls/neondoll/Core/ExternalIdentity"
	peer "github.com/Neon-Dolls/neondoll/Core/Peer"
	persistence "github.com/Neon-Dolls/neondoll/Core/Persistence"
	session "github.com/Neon-Dolls/neondoll/Core/Session"
	sessionevent "github.com/Neon-Dolls/neondoll/Core/SessionEvent"
	"github.com/Neon-Dolls/neondoll/test/peerfixture"
)

type transport struct {
	deliveries []sessionevent.Delivery
	err        error
}

func (t *transport) DeliverSessionEvent(_ context.Context, _ session.Owner, d sessionevent.Delivery) error {
	t.deliveries = append(t.deliveries, d)
	return t.err
}

func setup(t *testing.T, specs ...peerfixture.Binding) (persistence.Store, *session.Manager, *peer.Service, *externalidentity.PeerResolver, *sessionevent.Service, *transport) {
	t.Helper()
	ctx := context.Background()
	store, err := persistence.NewStore(filepath.Join(t.TempDir(), "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	directory, peers, err := peerfixture.New(ctx, store, "doll", specs...)
	if err != nil {
		t.Fatal(err)
	}
	sessions := session.New(store.(session.Store))
	transport := &transport{}
	events, err := sessionevent.New(store.(sessionevent.Store), sessions, sessions, transport, directory)
	if err != nil {
		t.Fatal(err)
	}
	return store, sessions, peers, directory, events, transport
}

func createRoute(t *testing.T, sessions *session.Manager, gateway, platform, subject, peerID, conversation string) *session.InteractionSession {
	t.Helper()
	created, err := sessions.Create(context.Background(), session.CreateRequest{Owner: session.Owner{Kind: session.OwnerGateway, InstanceID: gateway}, ExternalConversationRef: conversation})
	if err != nil {
		t.Fatal(err)
	}
	_, err = sessions.BindResolvedParticipant(context.Background(), created.ID, session.ParticipantSource{SessionID: created.ID, GatewayInstanceID: gateway, Platform: platform, SubjectID: subject, PrincipalID: peerID})
	if err != nil {
		t.Fatal(err)
	}
	return created
}

func TestSendTextUsesExactVerifiedRouteAndDurableDelivery(t *testing.T) {
	_, sessions, _, directory, events, transport := setup(t, peerfixture.Binding{PeerID: "peer", BindingID: "binding", Gateway: "gateway", Platform: "telegram", Subject: "42"})
	created := createRoute(t, sessions, "gateway", "telegram", "42", "peer", "chat")
	service, err := communication.New(directory, sessions, sessions, events)
	if err != nil {
		t.Fatal(err)
	}
	result, err := service.SendText(context.Background(), communication.SendTextRequest{RecipientPrincipalID: "peer", Text: "hello"})
	if err != nil || result.Status != sessionevent.DeliveryAccepted || result.SessionID != created.ID {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	if len(transport.deliveries) != 1 || transport.deliveries[0].Route == nil || transport.deliveries[0].Route.SubjectID != "42" {
		t.Fatalf("delivery=%+v", transport.deliveries)
	}
}

func TestRevokedRecentRouteFallsBackToOtherVerifiedRoute(t *testing.T) {
	_, sessions, peers, directory, events, transport := setup(t,
		peerfixture.Binding{PeerID: "peer", BindingID: "a", Gateway: "gateway-a", Platform: "telegram", Subject: "a"},
		peerfixture.Binding{PeerID: "peer", BindingID: "b", Gateway: "gateway-b", Platform: "matrix", Subject: "b"})
	older := createRoute(t, sessions, "gateway-b", "matrix", "b", "peer", "older")
	recent := createRoute(t, sessions, "gateway-a", "telegram", "a", "peer", "recent")
	// Refresh the revoked route's Session recency before revocation.
	sessions.BindResolvedParticipant(context.Background(), recent.ID, session.ParticipantSource{SessionID: recent.ID, GatewayInstanceID: "gateway-a", Platform: "telegram", SubjectID: "a", PrincipalID: "peer"})
	if err := peers.Revoke(context.Background(), "a", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	service, _ := communication.New(directory, sessions, sessions, events)
	listed, err := service.ListPeers(context.Background())
	if err != nil || len(listed) != 1 || listed[0].EligibleSessionCount != 1 {
		t.Fatalf("listed=%+v err=%v", listed, err)
	}
	result, err := service.SendText(context.Background(), communication.SendTextRequest{RecipientPrincipalID: "peer", Text: "fallback"})
	if err != nil || result.SessionID != older.ID {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	if got := transport.deliveries[len(transport.deliveries)-1].Route; got == nil || got.SubjectID != "b" {
		t.Fatalf("route=%+v", got)
	}
}

func TestPendingDeliveryFailsAfterExactRouteRevocation(t *testing.T) {
	_, sessions, peers, directory, events, transport := setup(t, peerfixture.Binding{PeerID: "peer", BindingID: "a", Gateway: "gateway", Platform: "telegram", Subject: "a"})
	createRoute(t, sessions, "gateway", "telegram", "a", "peer", "chat")
	service, _ := communication.New(directory, sessions, sessions, events)
	transport.err = errors.New("offline")
	pending, err := service.SendText(context.Background(), communication.SendTextRequest{RecipientPrincipalID: "peer", Text: "pending"})
	if err == nil || pending.Status != sessionevent.DeliveryPending {
		t.Fatalf("pending=%+v err=%v", pending, err)
	}
	if err := peers.Revoke(context.Background(), "a", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	transport.err = nil
	updated, err := events.RetryDelivery(context.Background(), pending.DeliveryID)
	if !errors.Is(err, sessionevent.ErrRecipientUnavailable) || updated.Status != sessionevent.DeliveryFailed {
		t.Fatalf("updated=%+v err=%v", updated, err)
	}
	if len(transport.deliveries) != 1 {
		t.Fatalf("revoked retry reached transport: %d", len(transport.deliveries))
	}
}

func TestUnknownRecipientIsNotRoutable(t *testing.T) {
	_, sessions, _, directory, events, _ := setup(t)
	service, _ := communication.New(directory, sessions, sessions, events)
	if _, err := service.SendText(context.Background(), communication.SendTextRequest{RecipientPrincipalID: "unknown", Text: "no"}); !errors.Is(err, communication.ErrUnknownRecipient) {
		t.Fatalf("err=%v", err)
	}
}
