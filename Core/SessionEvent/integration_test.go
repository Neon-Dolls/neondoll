package sessionevent_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Neon-Dolls/neondoll/Core/ActionPolicy"
	"github.com/Neon-Dolls/neondoll/Core/ExternalIdentity"
	"github.com/Neon-Dolls/neondoll/Core/Interaction"
	peer "github.com/Neon-Dolls/neondoll/Core/Peer"
	"github.com/Neon-Dolls/neondoll/Core/PermissionRequest"
	"github.com/Neon-Dolls/neondoll/Core/Persistence"
	"github.com/Neon-Dolls/neondoll/Core/Session"
	"github.com/Neon-Dolls/neondoll/Core/SessionEvent"
	"github.com/Neon-Dolls/neondoll/DollLink/Events"
	"github.com/Neon-Dolls/neondoll/test/peerfixture"
)

type recordingTransport struct {
	mu         sync.Mutex
	deliveries []sessionevent.Delivery
	owners     []session.Owner
	err        error
	errors     []error
}

type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) advance(duration time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(duration)
	c.mu.Unlock()
}

func (t *recordingTransport) DeliverSessionEvent(_ context.Context, owner session.Owner, delivery sessionevent.Delivery) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.owners = append(t.owners, owner)
	t.deliveries = append(t.deliveries, delivery)
	if len(t.errors) > 0 {
		err := t.errors[0]
		t.errors = t.errors[1:]
		return err
	}
	return t.err
}

func (t *recordingTransport) last() (sessionevent.Delivery, session.Owner) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.deliveries[len(t.deliveries)-1], t.owners[len(t.owners)-1]
}

type echoHandler struct{}

func (echoHandler) HandleInteraction(_ context.Context, _ *session.InteractionSession, event *events.Event) (*events.Event, error) {
	response := events.NewResponse(event.ID, event.DollID, "legacy response")
	return &response, nil
}

type resolutionHandler struct {
	mu       sync.Mutex
	requests []permissionrequest.ID
}

func (handler *resolutionHandler) HandlePermissionResolution(_ context.Context, request *permissionrequest.Request) error {
	handler.mu.Lock()
	defer handler.mu.Unlock()
	handler.requests = append(handler.requests, request.ID)
	return nil
}

type participantView struct {
	delegate *session.Manager
	include  bool
}

func (v *participantView) BindParticipant(ctx context.Context, id session.ID, principal string) (*session.ParticipantBinding, error) {
	return v.delegate.BindParticipant(ctx, id, principal)
}

func (v *participantView) ListParticipants(ctx context.Context, id session.ID) ([]*session.ParticipantBinding, error) {
	if !v.include {
		return nil, nil
	}
	return v.delegate.ListParticipants(ctx, id)
}

func (v *participantView) ListParticipantSessions(ctx context.Context, principal string) ([]*session.ParticipantBinding, error) {
	return v.delegate.ListParticipantSessions(ctx, principal)
}
func (v *participantView) BindResolvedParticipant(ctx context.Context, id session.ID, source session.ParticipantSource) (*session.ParticipantBinding, error) {
	return v.delegate.BindResolvedParticipant(ctx, id, source)
}
func (v *participantView) ReconcileParticipantSources(ctx context.Context, sources []session.ParticipantSource) error {
	return v.delegate.ReconcileParticipantSources(ctx, sources)
}
func (v *participantView) ListParticipantSources(ctx context.Context, id session.ID, principal string) ([]session.ParticipantSource, error) {
	if !v.include {
		return nil, nil
	}
	return v.delegate.ListParticipantSources(ctx, id, principal)
}

type eventFixture struct {
	store        persistence.Store
	sessions     *session.Manager
	resolver     *externalidentity.PeerResolver
	peers        *peer.Service
	requests     *permissionrequest.Manager
	delivery     *sessionevent.Service
	bridge       *sessionevent.PermissionBridge
	ingress      *interaction.GatewayIngress
	transport    *recordingTransport
	clock        *testClock
	session      *session.InteractionSession
	databasePath string
}

func newEventFixture(t *testing.T) *eventFixture {
	return newEventFixtureWithResolution(t, nil)
}

func newEventFixtureWithResolution(t *testing.T, resolution permissionrequest.ResolutionHandler) *eventFixture {
	t.Helper()
	databasePath := filepath.Join(t.TempDir(), "core.db")
	store, err := persistence.NewStore(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	sessions := session.New(store.(session.Store))
	created, err := sessions.Create(context.Background(), session.CreateRequest{
		Owner: session.Owner{Kind: session.OwnerGateway, InstanceID: "gateway-one"}, ExternalConversationRef: "chat-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	resolver, peerService, err := peerfixture.New(context.Background(), store, "doll",
		peerfixture.Binding{PeerID: "owner-zero", BindingID: "owner", Gateway: "gateway-one", Platform: "telegram", Subject: "owner-42", Protected: true},
		peerfixture.Binding{PeerID: "owner-zero", BindingID: "owner-backup", Gateway: "gateway-one", Platform: "telegram", Subject: "owner-99", Protected: true},
		peerfixture.Binding{PeerID: "member-seven", BindingID: "member", Gateway: "gateway-one", Platform: "telegram", Subject: "member-7"},
		peerfixture.Binding{PeerID: "other-owner", BindingID: "other", Gateway: "gateway-two", Platform: "telegram", Subject: "owner-42"})
	if err != nil {
		t.Fatal(err)
	}
	transport := &recordingTransport{}
	delivery, err := sessionevent.New(store.(sessionevent.Store), sessions, sessions, transport, resolver)
	if err != nil {
		t.Fatal(err)
	}
	clock := &testClock{now: time.Now().UTC()}
	requests := permissionrequest.NewWithClock(store.(permissionrequest.Store), actionpolicy.Default(), clock)
	authority, err := peerfixture.PrimaryAuthority(context.Background(), peerService, "owner-zero")
	if err != nil {
		t.Fatal(err)
	}
	var bridge *sessionevent.PermissionBridge
	if resolution != nil {
		bridge, err = sessionevent.NewPermissionBridge(requests, resolver, authority, sessions, sessions, delivery, resolution)
	} else {
		bridge, err = sessionevent.NewPermissionBridge(requests, resolver, authority, sessions, sessions, delivery)
	}
	if err != nil {
		t.Fatal(err)
	}
	router, err := interaction.NewRouter(sessions, echoHandler{})
	if err != nil {
		t.Fatal(err)
	}
	ingress, err := interaction.NewGatewayIngress("gateway-one", resolver, sessions, router, bridge)
	if err != nil {
		t.Fatal(err)
	}
	return &eventFixture{store: store, sessions: sessions, resolver: resolver, peers: peerService, requests: requests, delivery: delivery,
		bridge: bridge, ingress: ingress, transport: transport, clock: clock, session: created, databasePath: databasePath}
}

func TestAuthenticatedDecisionInvokesContinuationHandler(t *testing.T) {
	handler := &resolutionHandler{}
	f := newEventFixtureWithResolution(t, handler)
	f.admitOwner(t)
	request, err := f.requests.Create(context.Background(), permissionrequest.CreateRequest{
		DollID: "doll-1", RecipientPeerID: "owner-zero", Origin: permissionrequest.OriginVoluntary,
		Action: "read", Question: "May I read?", Capability: "runtime.info", Operation: "read",
		ExpiresAt: f.clock.Now().Add(time.Hour), Correlation: permissionrequest.Correlation{SessionID: string(f.session.ID)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.bridge.Present(context.Background(), request.ID); err != nil {
		t.Fatal(err)
	}
	decision, _ := sessionevent.NewEvent(f.session.ID, sessionevent.TypePermissionDecided,
		sessionevent.PermissionDecidedPayload{RequestID: string(request.ID), Decision: permissionrequest.DecisionApprove},
		sessionevent.Correlation{RequestID: string(request.ID)}, time.Now())
	if _, err = f.ingress.HandleSessionEvent(context.Background(), interaction.VerifiedExternalSender{Platform: "telegram", SubjectID: "owner-42"}, decision); err != nil {
		t.Fatal(err)
	}
	handler.mu.Lock()
	defer handler.mu.Unlock()
	if len(handler.requests) != 1 || handler.requests[0] != request.ID {
		t.Fatalf("resolution callbacks=%v", handler.requests)
	}
}

func TestAuthenticatedReusablePermissionDecisionIsAtomicAndIdempotent(t *testing.T) {
	handler := &resolutionHandler{}
	f := newEventFixtureWithResolution(t, handler)
	f.admitOwner(t)
	arguments := json.RawMessage(`{"value":"hello"}`)
	request, err := f.requests.Create(context.Background(), permissionrequest.CreateRequest{DollID: "doll", RecipientPeerID: "owner-zero", Origin: permissionrequest.OriginVoluntary,
		Action: "test.echo__run", Question: "May I use this in the future?", Capability: "test.echo", Operation: "run", Arguments: arguments,
		ExpiresAt: f.clock.Now().Add(time.Hour), Correlation: permissionrequest.Correlation{SessionID: string(f.session.ID)}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.bridge.Present(context.Background(), request.ID); err != nil {
		t.Fatal(err)
	}
	presented, _ := f.transport.last()
	var presentation sessionevent.PermissionRequestedPayload
	if err = json.Unmarshal(presented.Event.Payload, &presentation); err != nil || len(presentation.Choices) != 3 || presentation.Choices[2] != permissionrequest.DecisionApproveFuture {
		t.Fatalf("enforceable permission choices=%#v error=%v", presentation.Choices, err)
	}
	decision, err := sessionevent.NewEvent(f.session.ID, sessionevent.TypePermissionDecided,
		sessionevent.PermissionDecidedPayload{RequestID: string(request.ID), Decision: permissionrequest.DecisionApproveFuture},
		sessionevent.Correlation{RequestID: string(request.ID)}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := f.ingress.HandleSessionEvent(context.Background(), interaction.VerifiedExternalSender{Platform: "telegram", SubjectID: "owner-42"}, decision)
	if err != nil || resolved.Status != permissionrequest.StatusApproved || resolved.ApprovalUse != peer.GrantReusable {
		t.Fatalf("resolved=%#v error=%v", resolved, err)
	}
	records, err := f.peers.AuthorityDecisions(context.Background())
	if err != nil || len(records) != 1 || records[0].Use != peer.GrantReusable || records[0].ExpiresAt != nil || records[0].Action != (peer.ActionScope{Capability: "test.echo", Operation: "run"}) {
		t.Fatalf("records=%#v error=%v", records, err)
	}
	if _, err = f.ingress.HandleSessionEvent(context.Background(), interaction.VerifiedExternalSender{Platform: "telegram", SubjectID: "owner-42"}, decision); err != nil {
		t.Fatal(err)
	}
	if records, err = f.peers.AuthorityDecisions(context.Background()); err != nil || len(records) != 1 {
		t.Fatalf("replay records=%#v error=%v", records, err)
	}
}

func TestFormerPrimaryCannotDecideRequestAfterRelease(t *testing.T) {
	f := newEventFixture(t)
	f.admitOwner(t)
	request := f.createRequest(t)
	if _, err := f.bridge.Present(context.Background(), request.ID); err != nil {
		t.Fatal(err)
	}
	state, err := f.peers.Primary(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	state, err = f.peers.RequestPrimaryRelease(context.Background(), state.LastEventID, "test release request")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	release := peer.PrimaryEvent{SchemaVersion: peer.SchemaVersion, EventID: "release-owner-zero", Type: peer.PrimaryReleaseGrant, At: now, TieBreaker: "release-owner-zero", ActorKind: peer.ActorPeer, ActorPeerID: "owner-zero", PeerID: "owner-zero", Assurance: peer.AssuranceReverified, Provenance: "test release"}
	if _, err = f.store.(peer.Store).ApplyPrimaryEvent(context.Background(), "doll", release, state.LastEventID); err != nil {
		t.Fatal(err)
	}
	decision, _ := sessionevent.NewEvent(f.session.ID, sessionevent.TypePermissionDecided,
		sessionevent.PermissionDecidedPayload{RequestID: string(request.ID), Decision: permissionrequest.DecisionApprove},
		sessionevent.Correlation{RequestID: string(request.ID)}, now)
	if _, err = f.ingress.HandleSessionEvent(context.Background(), interaction.VerifiedExternalSender{Platform: "telegram", SubjectID: "owner-42"}, decision); !errors.Is(err, permissionrequest.ErrUnauthorized) {
		t.Fatalf("former Primary decision error = %v, want unauthorized", err)
	}
	stored, err := f.requests.Get(context.Background(), request.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Status != permissionrequest.StatusPending || stored.RecipientPeerID != "owner-zero" {
		t.Fatalf("request after release = %#v", stored)
	}
}

func (f *eventFixture) admitOwner(t *testing.T) {
	t.Helper()
	event := events.NewDollMessage("legacy-1", "doll-1", "hello")
	response, err := f.ingress.HandleVerifiedInteraction(context.Background(), f.session.ID,
		interaction.VerifiedExternalSender{Platform: "telegram", SubjectID: "owner-42"}, &event)
	if err != nil || response.CorrelationID != event.ID {
		t.Fatalf("legacy interaction response=%#v err=%v", response, err)
	}
}

func (f *eventFixture) createRequest(t *testing.T) *permissionrequest.Request {
	t.Helper()
	request, err := f.requests.Create(context.Background(), permissionrequest.CreateRequest{
		DollID: "doll-1", RecipientPeerID: "owner-zero", Origin: permissionrequest.OriginVoluntary,
		Question: "May I continue?", ExpiresAt: f.clock.Now().Add(time.Hour),
		Correlation: permissionrequest.Correlation{SessionID: string(f.session.ID), TurnID: "turn-1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return request
}

func TestCoreInitiatedPermissionDeliveryAndOwnerDecisions(t *testing.T) {
	f := newEventFixture(t)
	f.admitOwner(t)
	request := f.createRequest(t)
	delivery, err := f.bridge.Present(context.Background(), request.ID)
	if err != nil {
		t.Fatal(err)
	}
	if delivery.Status != sessionevent.DeliveryAccepted || delivery.TargetPrincipalID != "owner-zero" {
		t.Fatalf("delivery = %#v", delivery)
	}
	got, owner := f.transport.last()
	if got.ID != delivery.ID || got.Event.ID == "" || owner != f.session.Owner || got.Event.Correlation.RequestID != string(request.ID) {
		t.Fatalf("transport delivery=%#v owner=%#v", got, owner)
	}
	var presentation sessionevent.PermissionRequestedPayload
	if err = json.Unmarshal(got.Event.Payload, &presentation); err != nil || len(presentation.Choices) != 2 {
		t.Fatalf("permission choices=%#v error=%v", presentation.Choices, err)
	}

	decision, err := sessionevent.NewEvent(f.session.ID, sessionevent.TypePermissionDecided,
		sessionevent.PermissionDecidedPayload{RequestID: string(request.ID), Decision: permissionrequest.DecisionApprove},
		sessionevent.Correlation{RequestID: string(request.ID)}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := f.ingress.HandleSessionEvent(context.Background(), interaction.VerifiedExternalSender{Platform: "telegram", SubjectID: "owner-42"}, decision)
	if err != nil || resolved.Status != permissionrequest.StatusApproved || resolved.ResolvingAuthority != "owner-zero" {
		t.Fatalf("approved request=%#v err=%v", resolved, err)
	}
	// Replaying the same authenticated decision is idempotent and never executes anything.
	replayed, err := f.ingress.HandleSessionEvent(context.Background(), interaction.VerifiedExternalSender{Platform: "telegram", SubjectID: "owner-42"}, decision)
	if err != nil || replayed.Status != permissionrequest.StatusApproved {
		t.Fatalf("replayed request=%#v err=%v", replayed, err)
	}
	conflict, _ := sessionevent.NewEvent(f.session.ID, sessionevent.TypePermissionDecided,
		sessionevent.PermissionDecidedPayload{RequestID: string(request.ID), Decision: permissionrequest.DecisionDeny},
		decision.Correlation, time.Now())
	if _, err := f.ingress.HandleSessionEvent(context.Background(), interaction.VerifiedExternalSender{Platform: "telegram", SubjectID: "owner-42"}, conflict); !errors.Is(err, permissionrequest.ErrInvalidTransition) {
		t.Fatalf("conflicting decision error = %v", err)
	}

	deniedRequest := f.createRequest(t)
	if _, err := f.bridge.Present(context.Background(), deniedRequest.ID); err != nil {
		t.Fatal(err)
	}
	denial, _ := sessionevent.NewEvent(f.session.ID, sessionevent.TypePermissionDecided,
		sessionevent.PermissionDecidedPayload{RequestID: string(deniedRequest.ID), Decision: permissionrequest.DecisionDeny},
		sessionevent.Correlation{RequestID: string(deniedRequest.ID)}, time.Now())
	denied, err := f.ingress.HandleSessionEvent(context.Background(), interaction.VerifiedExternalSender{Platform: "telegram", SubjectID: "owner-42"}, denial)
	if err != nil || denied.Status != permissionrequest.StatusDenied {
		t.Fatalf("denied request=%#v err=%v", denied, err)
	}
}

func TestPermissionDecisionIsolationAndClosedSession(t *testing.T) {
	f := newEventFixture(t)
	f.admitOwner(t)
	request := f.createRequest(t)
	decision, _ := sessionevent.NewEvent(f.session.ID, sessionevent.TypePermissionDecided,
		sessionevent.PermissionDecidedPayload{RequestID: string(request.ID), Decision: permissionrequest.DecisionApprove},
		sessionevent.Correlation{RequestID: string(request.ID)}, time.Now())
	for name, sender := range map[string]interaction.VerifiedExternalSender{
		"unmapped":   {Platform: "telegram", SubjectID: "unknown"},
		"wrong peer": {Platform: "telegram", SubjectID: "member-7"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := f.ingress.HandleSessionEvent(context.Background(), sender, decision); !errors.Is(err, permissionrequest.ErrUnauthorized) {
				t.Fatalf("error = %v", err)
			}
		})
	}
	if _, err := f.sessions.Close(context.Background(), f.session.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.bridge.Present(context.Background(), request.ID); !errors.Is(err, sessionevent.ErrRecipientUnavailable) {
		t.Fatalf("closed session delivery error = %v", err)
	}
	if _, err := f.ingress.HandleSessionEvent(context.Background(), interaction.VerifiedExternalSender{Platform: "telegram", SubjectID: "owner-42"}, decision); !errors.Is(err, interaction.ErrClosedSession) {
		t.Fatalf("closed session decision error = %v", err)
	}
}

func TestPermissionDecisionValidatesExactActingBinding(t *testing.T) {
	f := newEventFixture(t)
	f.admitOwner(t)
	request := f.createRequest(t)
	if _, err := f.bridge.Present(context.Background(), request.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.peers.Revoke(context.Background(), "owner", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	decision, _ := sessionevent.NewEvent(f.session.ID, sessionevent.TypePermissionDecided,
		sessionevent.PermissionDecidedPayload{RequestID: string(request.ID), Decision: permissionrequest.DecisionApprove},
		sessionevent.Correlation{RequestID: string(request.ID)}, time.Now())
	if _, err := f.ingress.HandleSessionEvent(context.Background(), interaction.VerifiedExternalSender{Platform: "telegram", SubjectID: "owner-42"}, decision); !errors.Is(err, permissionrequest.ErrUnauthorized) {
		t.Fatalf("revoked acting binding rescued by valid backup: %v", err)
	}
	stored, err := f.requests.Get(context.Background(), request.ID)
	if err != nil || stored.Status != permissionrequest.StatusPending {
		t.Fatalf("decision committed through invalid binding: %+v err=%v", stored, err)
	}
}

func TestUnestablishedPrimaryAuthorityFailsClosed(t *testing.T) {
	f := newEventFixture(t)
	disabledAuthority := sessionevent.NewPrimaryAuthority(nil)
	disabled, err := sessionevent.NewPermissionBridge(f.requests, f.resolver, disabledAuthority, f.sessions, f.sessions, f.delivery)
	if err != nil {
		t.Fatal(err)
	}
	request := f.createRequest(t)
	if _, err = disabled.Present(context.Background(), request.ID); !errors.Is(err, permissionrequest.ErrUnauthorized) {
		t.Fatalf("uninitialized authority error=%v", err)
	}
}

func TestExplicitDeliveryRouteMustMatchEventSession(t *testing.T) {
	f := newEventFixture(t)
	f.admitOwner(t)
	other, err := f.sessions.Create(context.Background(), session.CreateRequest{Owner: session.Owner{Kind: session.OwnerGateway, InstanceID: "gateway-one"}, ExternalConversationRef: "chat-2"})
	if err != nil {
		t.Fatal(err)
	}
	route := session.ParticipantSource{SessionID: other.ID, GatewayInstanceID: "gateway-one", Platform: "telegram", SubjectID: "owner-42", PrincipalID: "owner-zero"}
	if _, err = f.sessions.BindResolvedParticipant(context.Background(), other.ID, route); err != nil {
		t.Fatal(err)
	}
	event, err := sessionevent.NewEvent(f.session.ID, sessionevent.TypeMessage, sessionevent.MessagePayload{Parts: []sessionevent.MessagePart{{Type: sessionevent.PartText, Text: "hello"}}}, sessionevent.Correlation{}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.delivery.EmitToRoute(context.Background(), event, "owner-zero", &route); !errors.Is(err, sessionevent.ErrRecipientUnavailable) {
		t.Fatalf("cross-Session emission error=%v", err)
	}
	before := len(f.transport.deliveries)
	now := time.Now().UTC()
	pending := &sessionevent.Delivery{ID: "cross-session", Event: event, TargetPrincipalID: "owner-zero", Owner: session.Owner{Kind: session.OwnerGateway, InstanceID: "gateway-one"}, Route: &route, Status: sessionevent.DeliveryPending, CreatedAt: now, UpdatedAt: now}
	if err = f.store.(sessionevent.Store).CreateDelivery(context.Background(), pending); err != nil {
		t.Fatal(err)
	}
	updated, err := f.delivery.RetryDelivery(context.Background(), pending.ID)
	if !errors.Is(err, sessionevent.ErrRecipientUnavailable) || updated.Status != sessionevent.DeliveryFailed {
		t.Fatalf("cross-Session retry=%+v err=%v", updated, err)
	}
	if len(f.transport.deliveries) != before {
		t.Fatal("cross-Session route reached external transport")
	}
}

func TestPermissionDecisionMustArriveThroughPresentedSession(t *testing.T) {
	f := newEventFixture(t)
	f.admitOwner(t)
	request := f.createRequest(t)
	if _, err := f.bridge.Present(context.Background(), request.ID); err != nil {
		t.Fatal(err)
	}
	other, err := f.sessions.Create(context.Background(), session.CreateRequest{
		Owner: session.Owner{Kind: session.OwnerGateway, InstanceID: "gateway-one"}, ExternalConversationRef: "chat-2",
	})
	if err != nil {
		t.Fatal(err)
	}
	legacy := events.NewDollMessage("legacy-2", "doll-1", "join second session")
	if _, err := f.ingress.HandleVerifiedInteraction(context.Background(), other.ID,
		interaction.VerifiedExternalSender{Platform: "telegram", SubjectID: "owner-42"}, &legacy); err != nil {
		t.Fatal(err)
	}
	decision, _ := sessionevent.NewEvent(other.ID, sessionevent.TypePermissionDecided,
		sessionevent.PermissionDecidedPayload{RequestID: string(request.ID), Decision: permissionrequest.DecisionApprove},
		sessionevent.Correlation{RequestID: string(request.ID)}, time.Now())
	if _, err := f.ingress.HandleSessionEvent(context.Background(), interaction.VerifiedExternalSender{Platform: "telegram", SubjectID: "owner-42"}, decision); !errors.Is(err, permissionrequest.ErrUnauthorized) {
		t.Fatalf("cross-session decision error = %v", err)
	}
	valid, _ := sessionevent.NewEvent(f.session.ID, sessionevent.TypePermissionDecided,
		sessionevent.PermissionDecidedPayload{RequestID: string(request.ID), Decision: permissionrequest.DecisionApprove},
		sessionevent.Correlation{RequestID: string(request.ID)}, time.Now())
	approved, err := f.ingress.HandleSessionEvent(context.Background(), interaction.VerifiedExternalSender{Platform: "telegram", SubjectID: "owner-42"}, valid)
	if err != nil || approved.Status != permissionrequest.StatusApproved {
		t.Fatalf("valid decision=%#v error=%v", approved, err)
	}
	// A replay through the original Session remains idempotent.
	if replayed, err := f.ingress.HandleSessionEvent(context.Background(), interaction.VerifiedExternalSender{Platform: "telegram", SubjectID: "owner-42"}, valid); err != nil || replayed.Status != permissionrequest.StatusApproved {
		t.Fatalf("valid replay=%#v error=%v", replayed, err)
	}
}

func TestExpiredAndUnrelatedPermissionDecisionsAreRejected(t *testing.T) {
	f := newEventFixture(t)
	f.admitOwner(t)
	expired := f.createRequest(t)
	if _, err := f.bridge.Present(context.Background(), expired.ID); err != nil {
		t.Fatal(err)
	}
	f.clock.advance(2 * time.Hour)
	decision, _ := sessionevent.NewEvent(f.session.ID, sessionevent.TypePermissionDecided,
		sessionevent.PermissionDecidedPayload{RequestID: string(expired.ID), Decision: permissionrequest.DecisionApprove},
		sessionevent.Correlation{RequestID: string(expired.ID)}, time.Now())
	if _, err := f.ingress.HandleSessionEvent(context.Background(), interaction.VerifiedExternalSender{Platform: "telegram", SubjectID: "owner-42"}, decision); !errors.Is(err, permissionrequest.ErrExpired) {
		t.Fatalf("expired decision error = %v", err)
	}

	other, err := f.requests.Create(context.Background(), permissionrequest.CreateRequest{
		DollID: "doll-1", RecipientPeerID: "other-owner", Origin: permissionrequest.OriginVoluntary,
		Question: "Other owner's question", ExpiresAt: f.clock.Now().Add(time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	unrelated, _ := sessionevent.NewEvent(f.session.ID, sessionevent.TypePermissionDecided,
		sessionevent.PermissionDecidedPayload{RequestID: string(other.ID), Decision: permissionrequest.DecisionApprove},
		sessionevent.Correlation{RequestID: string(other.ID)}, time.Now())
	if _, err := f.ingress.HandleSessionEvent(context.Background(), interaction.VerifiedExternalSender{Platform: "telegram", SubjectID: "owner-42"}, unrelated); !errors.Is(err, permissionrequest.ErrUnauthorized) {
		t.Fatalf("unrelated decision error = %v", err)
	}
}

func TestPendingDeliverySurvivesRestartAndReplaysWithStableIdentity(t *testing.T) {
	f := newEventFixture(t)
	f.admitOwner(t)
	request := f.createRequest(t)
	event, err := sessionevent.NewEvent(f.session.ID, sessionevent.TypePermissionRequested, sessionevent.PermissionRequestedPayload{
		RequestID: string(request.ID), Question: request.Question, Origin: string(request.Origin), ExpiresAt: request.ExpiresAt,
	}, sessionevent.Correlation{RequestID: string(request.ID)}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	routes, err := f.sessions.ListParticipantSources(context.Background(), f.session.ID, "owner-zero")
	if err != nil || len(routes) != 1 {
		t.Fatalf("routes=%+v err=%v", routes, err)
	}
	pending := &sessionevent.Delivery{ID: "delivery-stable", Event: event, TargetPrincipalID: "owner-zero", Owner: f.session.Owner, Route: &routes[0],
		Status: sessionevent.DeliveryPending, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()}
	presentation := sessionevent.PermissionPresentation{RequestID: string(request.ID), SessionID: f.session.ID, DeliveryID: pending.ID, CreatedAt: pending.CreatedAt}
	if err := f.store.(sessionevent.Store).CreatePermissionDelivery(context.Background(), pending, presentation); err != nil {
		t.Fatal(err)
	}
	if err := f.store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := persistence.NewStore(f.databasePath)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	sessions := session.New(reopened.(session.Store))
	resolver, _, err := peerfixture.New(context.Background(), reopened, "doll")
	if err != nil {
		t.Fatal(err)
	}
	transport := &recordingTransport{}
	service, err := sessionevent.New(reopened.(sessionevent.Store), sessions, sessions, transport, resolver)
	if err != nil {
		t.Fatal(err)
	}
	replayed, err := service.ReplayPending(context.Background())
	if err != nil || len(replayed) != 1 || replayed[0].ID != pending.ID || replayed[0].Event.ID != event.ID || replayed[0].Status != sessionevent.DeliveryAccepted {
		t.Fatalf("replayed=%#v err=%v", replayed, err)
	}
	restored, err := reopened.(sessionevent.Store).LoadPermissionPresentation(context.Background(), string(request.ID))
	if err != nil || restored.SessionID != f.session.ID || restored.DeliveryID != pending.ID {
		t.Fatalf("restored presentation=%#v error=%v", restored, err)
	}
}

func TestReplayRevalidatesTargetRecipientMembership(t *testing.T) {
	f := newEventFixture(t)
	f.admitOwner(t)
	event, _ := sessionevent.NewEvent(f.session.ID, sessionevent.TypeStatus, sessionevent.StatusPayload{Status: "waiting"}, sessionevent.Correlation{}, time.Now())
	routes, err := f.sessions.ListParticipantSources(context.Background(), f.session.ID, "owner-zero")
	if err != nil || len(routes) != 1 {
		t.Fatal(err)
	}
	pending := &sessionevent.Delivery{ID: "delivery-membership", Event: event, TargetPrincipalID: "owner-zero", Owner: f.session.Owner, Route: &routes[0],
		Status: sessionevent.DeliveryPending, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()}
	if err := f.store.(sessionevent.Store).CreateDelivery(context.Background(), pending); err != nil {
		t.Fatal(err)
	}
	view := &participantView{delegate: f.sessions, include: false}
	service, err := sessionevent.New(f.store.(sessionevent.Store), f.sessions, view, f.transport, f.resolver)
	if err != nil {
		t.Fatal(err)
	}
	replayed, err := service.ReplayPending(context.Background())
	if err != nil || len(replayed) != 1 || replayed[0].Status != sessionevent.DeliveryFailed || replayed[0].Error != sessionevent.ErrRecipientUnavailable.Error() {
		t.Fatalf("replayed=%#v error=%v", replayed, err)
	}
	if len(f.transport.deliveries) != 0 {
		// No SessionEvent delivery should reach the adapter after membership is removed.
		t.Fatalf("unexpected transport deliveries = %d", len(f.transport.deliveries))
	}
}

func TestTransientDeliveryFailureRetriesWithStableDeliveryID(t *testing.T) {
	f := newEventFixture(t)
	f.admitOwner(t)
	f.transport.errors = []error{errors.New("temporary gateway outage"), nil}
	request := f.createRequest(t)
	first, err := f.bridge.Present(context.Background(), request.ID)
	if err == nil || first.Status != sessionevent.DeliveryPending || first.ID == "" {
		t.Fatalf("first delivery=%#v error=%v", first, err)
	}
	second, err := f.bridge.Present(context.Background(), request.ID)
	if err != nil || second.Status != sessionevent.DeliveryAccepted || second.ID != first.ID || second.Event.ID != first.Event.ID {
		t.Fatalf("retry delivery=%#v error=%v", second, err)
	}
	if len(f.transport.deliveries) != 2 || f.transport.deliveries[0].ID != f.transport.deliveries[1].ID {
		t.Fatalf("transport attempts = %#v", f.transport.deliveries)
	}

	terminalEvent, _ := sessionevent.NewEvent(f.session.ID, sessionevent.TypeStatus, sessionevent.StatusPayload{Status: "terminal"}, sessionevent.Correlation{}, time.Now())
	f.transport.errors = []error{sessionevent.TerminalDeliveryError(errors.New("adapter rejected destination"))}
	terminal, err := f.delivery.Emit(context.Background(), terminalEvent, "owner-zero")
	if err == nil || terminal.Status != sessionevent.DeliveryFailed {
		t.Fatalf("terminal delivery=%#v error=%v", terminal, err)
	}
}
