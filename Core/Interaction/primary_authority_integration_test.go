package interaction_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	actionpolicy "github.com/Neon-Dolls/neondoll/Core/ActionPolicy"
	body "github.com/Neon-Dolls/neondoll/Core/Body"
	communication "github.com/Neon-Dolls/neondoll/Core/Communication"
	dollmind "github.com/Neon-Dolls/neondoll/Core/DollMind"
	externalidentity "github.com/Neon-Dolls/neondoll/Core/ExternalIdentity"
	inference "github.com/Neon-Dolls/neondoll/Core/Inference"
	interaction "github.com/Neon-Dolls/neondoll/Core/Interaction"
	peer "github.com/Neon-Dolls/neondoll/Core/Peer"
	permissionrequest "github.com/Neon-Dolls/neondoll/Core/PermissionRequest"
	persistence "github.com/Neon-Dolls/neondoll/Core/Persistence"
	session "github.com/Neon-Dolls/neondoll/Core/Session"
	sessionevent "github.com/Neon-Dolls/neondoll/Core/SessionEvent"
	"github.com/Neon-Dolls/neondoll/DollLink/Events"
	"github.com/Neon-Dolls/neondoll/test/peerfixture"
)

type authorityToolHandler struct {
	executor   *dollmind.ToolExecutor
	result     inference.ToolResult
	effect     string
	capability string
	operation  string
	resource   string
	revokes    string
}

type recordingCommunication struct {
	requests []communication.SendTextRequest
}

type delegatedAuthorityHandler struct {
	executor *dollmind.ToolExecutor
	toolName string
	args     map[string]any
	result   inference.ToolResult
}

func (h *delegatedAuthorityHandler) HandleInteraction(ctx context.Context, _ *session.InteractionSession, event *events.Event) (*events.Event, error) {
	var selected *inference.Tool
	for _, candidate := range h.executor.Tools() {
		if candidate.Name == h.toolName {
			copy := candidate
			selected = &copy
			break
		}
	}
	if selected == nil {
		t := events.NewResponse(event.ID, event.DollID, "missing tool")
		return &t, nil
	}
	h.result = h.executor.ExecuteCall(ctx, inference.ToolCall{ID: "delegated-authority", Name: selected.Name, Arguments: h.args}, selected)
	response := events.NewResponse(event.ID, event.DollID, "authority processed")
	return &response, nil
}

func (s *recordingCommunication) ListPeers(context.Context) ([]communication.Peer, error) {
	return nil, nil
}
func (s *recordingCommunication) SendText(_ context.Context, request communication.SendTextRequest) (communication.Result, error) {
	s.requests = append(s.requests, request)
	return communication.Result{DeliveryID: "delivered", Status: sessionevent.DeliveryAccepted}, nil
}

func (h *authorityToolHandler) HandleInteraction(ctx context.Context, _ *session.InteractionSession, event *events.Event) (*events.Event, error) {
	var tool *inference.Tool
	for _, candidate := range h.executor.Tools() {
		if candidate.Name == "core.peers__authority_decision" {
			copy := candidate
			tool = &copy
			break
		}
	}
	capability, operation := h.capability, h.operation
	if capability == "" {
		capability = "test.echo"
	}
	if operation == "" {
		operation = "run"
	}
	h.result = h.executor.ExecuteCall(ctx, inference.ToolCall{ID: "authority", Name: tool.Name, Arguments: map[string]any{"effect": h.effect, "capability": capability, "operation": operation, "resource": h.resource, "revokes_decision_id": h.revokes}}, tool)
	response := events.NewResponse(event.ID, event.DollID, "authority processed")
	return &response, nil
}

func TestReusableAuthorityAtApprovalGateAndBodyGuard(t *testing.T) {
	store, err := persistence.NewStore(filepath.Join(t.TempDir(), "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	resolver, peers, err := peerfixture.New(context.Background(), store, "doll", peerfixture.Binding{PeerID: "primary", BindingID: "binding", Gateway: "gateway", Platform: "telegram", Subject: "primary", Protected: true})
	if err != nil {
		t.Fatal(err)
	}
	registry := body.NewRegistry()
	actionBody := &authorityTestBody{}
	if err = registry.Register(actionBody); err != nil {
		t.Fatal(err)
	}
	guardAuthority := &countingBodyAuthority{decision: body.AuthorityAllow}
	policy, err := actionpolicy.New([]actionpolicy.Rule{{Capability: "test.echo", Operation: "run", Decision: actionpolicy.DecisionRequireApproval, Reason: "approval gate"}})
	if err != nil {
		t.Fatal(err)
	}
	requests := permissionrequest.New(store.(permissionrequest.Store), policy)
	executor := dollmind.NewToolExecutor(registry, body.NewGuard(registry, guardAuthority), policy, "doll", dollmind.WithPeerRelationships(peers), dollmind.WithPermissionRequests(requests, time.Hour))
	handler := &authorityToolHandler{executor: executor, effect: "allow"}
	sessions := session.New(store.(session.Store))
	created, _ := sessions.Create(context.Background(), session.CreateRequest{Owner: session.Owner{Kind: session.OwnerGateway, InstanceID: "gateway"}, ExternalConversationRef: "approval"})
	router, _ := interaction.NewRouter(sessions, handler)
	ingress, _ := interaction.NewGatewayIngress(externalidentity.GatewayInstanceID("gateway"), resolver, sessions, router)
	tool := inference.Tool{Name: "test.echo__run", CapabilityID: "test.echo", OperationID: "run", InputSchema: map[string]any{"type": "object"}}
	call := inference.ToolCall{ID: "gate", Name: tool.Name}
	without := executor.ExecuteCall(context.Background(), call, &tool)
	if without.Error == nil || without.Error.PermissionRequestID == "" || guardAuthority.calls != 0 {
		t.Fatalf("without=%+v guard=%d", without, guardAuthority.calls)
	}
	event := events.NewDollMessage("allow", "doll", "allow")
	if _, err = ingress.HandleVerifiedInteraction(context.Background(), created.ID, interaction.VerifiedExternalSender{Platform: "telegram", SubjectID: "primary"}, &event); err != nil || handler.result.Status != inference.ToolResultSuccess {
		t.Fatalf("issue allow err=%v result=%+v", err, handler.result)
	}
	allowID, _ := handler.result.Result["decision_id"].(string)
	if result := executor.ExecuteCall(context.Background(), inference.ToolCall{ID: "allowed", Name: tool.Name}, &tool); result.Status != inference.ToolResultSuccess || guardAuthority.calls != 1 {
		t.Fatalf("allowed=%+v guard=%d", result, guardAuthority.calls)
	}
	handler.effect, handler.revokes = "revoke", allowID
	event = events.NewDollMessage("revoke", "doll", "revoke")
	if _, err = ingress.HandleVerifiedInteraction(context.Background(), created.ID, interaction.VerifiedExternalSender{Platform: "telegram", SubjectID: "primary"}, &event); err != nil {
		t.Fatal(err)
	}
	revoked := executor.ExecuteCall(context.Background(), inference.ToolCall{ID: "revoked", Name: tool.Name}, &tool)
	if revoked.Error == nil || revoked.Error.PermissionRequestID == "" || guardAuthority.calls != 1 {
		t.Fatalf("revoked=%+v guard=%d", revoked, guardAuthority.calls)
	}
	handler.effect, handler.revokes = "prohibit", ""
	event = events.NewDollMessage("prohibit", "doll", "prohibit")
	if _, err = ingress.HandleVerifiedInteraction(context.Background(), created.ID, interaction.VerifiedExternalSender{Platform: "telegram", SubjectID: "primary"}, &event); err != nil {
		t.Fatal(err)
	}
	prohibited := executor.ExecuteCall(context.Background(), inference.ToolCall{ID: "prohibited", Name: tool.Name}, &tool)
	if prohibited.Error == nil || prohibited.Error.Code != "action_denied" || prohibited.Error.PermissionRequestID != "" || guardAuthority.calls != 1 {
		t.Fatalf("prohibited=%+v guard=%d", prohibited, guardAuthority.calls)
	}
	handler.effect = "allow"
	event = events.NewDollMessage("allow-guard", "doll", "allow again")
	_, _ = ingress.HandleVerifiedInteraction(context.Background(), created.ID, interaction.VerifiedExternalSender{Platform: "telegram", SubjectID: "primary"}, &event)
	guardAuthority.decision = body.AuthorityDeny
	guarded := executor.ExecuteCall(context.Background(), inference.ToolCall{ID: "guarded", Name: tool.Name}, &tool)
	if guarded.Status != inference.ToolResultFailure || guardAuthority.calls != 2 {
		t.Fatalf("guarded=%+v guard=%d", guarded, guardAuthority.calls)
	}
}

type countingBodyAuthority struct {
	decision body.AuthorityDecision
	calls    int
}

func (a *countingBodyAuthority) Evaluate(body.AuthorityRequest) body.AuthorityResult {
	a.calls++
	return body.AuthorityResult{Decision: a.decision}
}

func TestPrimaryAuthorityDecisionUsesAuthenticatedGatewayToolPath(t *testing.T) {
	store, err := persistence.NewStore(filepath.Join(t.TempDir(), "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	resolver, peers, err := peerfixture.New(context.Background(), store, "doll",
		peerfixture.Binding{PeerID: "primary", BindingID: "primary-binding", Gateway: "gateway", Platform: "telegram", Subject: "primary-account", Protected: true},
		peerfixture.Binding{PeerID: "ordinary", BindingID: "ordinary-binding", Gateway: "gateway", Platform: "telegram", Subject: "ordinary-account"})
	if err != nil {
		t.Fatal(err)
	}
	registry := body.NewRegistry()
	actionBody := &authorityTestBody{}
	if err = registry.Register(actionBody); err != nil {
		t.Fatal(err)
	}
	executor := dollmind.NewToolExecutor(registry, body.NewGuard(registry, allowBodyAuthority{}), actionpolicy.Default(), "doll", dollmind.WithPeerRelationships(peers))
	handler := &authorityToolHandler{executor: executor, effect: "prohibit"}
	sessions := session.New(store.(session.Store))
	created, err := sessions.Create(context.Background(), session.CreateRequest{Owner: session.Owner{Kind: session.OwnerGateway, InstanceID: "gateway"}, ExternalConversationRef: "chat"})
	if err != nil {
		t.Fatal(err)
	}
	router, _ := interaction.NewRouter(sessions, handler)
	ingress, _ := interaction.NewGatewayIngress(externalidentity.GatewayInstanceID("gateway"), resolver, sessions, router)
	actionTool := inference.Tool{Name: "test.echo__run", CapabilityID: "test.echo", OperationID: "run", InputSchema: map[string]any{"type": "object"}}
	if result := executor.ExecuteCall(context.Background(), inference.ToolCall{ID: "default", Name: actionTool.Name}, &actionTool); result.Status != inference.ToolResultSuccess {
		t.Fatalf("default autonomy result=%+v", result)
	}
	event := events.NewDollMessage("event-primary", "doll", "prohibit the action")
	if _, err = ingress.HandleVerifiedInteraction(context.Background(), created.ID, interaction.VerifiedExternalSender{Platform: "telegram", SubjectID: "primary-account"}, &event); err != nil {
		t.Fatal(err)
	}
	if handler.result.Status != inference.ToolResultSuccess {
		t.Fatalf("Primary result=%+v", handler.result)
	}
	if result := executor.ExecuteCall(context.Background(), inference.ToolCall{ID: "prohibited", Name: actionTool.Name}, &actionTool); result.Status != inference.ToolResultFailure || result.Error == nil || result.Error.Code != "action_denied" {
		t.Fatalf("prohibited result=%+v", result)
	}
	handler.effect = "allow"
	event = events.NewDollMessage("event-allow", "doll", "allow the action")
	if _, err = ingress.HandleVerifiedInteraction(context.Background(), created.ID, interaction.VerifiedExternalSender{Platform: "telegram", SubjectID: "primary-account"}, &event); err != nil || handler.result.Status != inference.ToolResultSuccess {
		t.Fatalf("allow ingress err=%v result=%+v", err, handler.result)
	}
	if result := executor.ExecuteCall(context.Background(), inference.ToolCall{ID: "allowed", Name: actionTool.Name}, &actionTool); result.Status != inference.ToolResultSuccess {
		t.Fatalf("later allowance result=%+v", result)
	}
	handler.effect = "prohibit"
	event = events.NewDollMessage("event-ordinary", "doll", "attempt authority")
	if _, err = ingress.HandleVerifiedInteraction(context.Background(), created.ID, interaction.VerifiedExternalSender{Platform: "telegram", SubjectID: "ordinary-account"}, &event); err != nil {
		t.Fatal(err)
	}
	if handler.result.Status != inference.ToolResultFailure {
		t.Fatalf("ordinary Peer result=%+v", handler.result)
	}
}

func TestDelegatedAuthorityUsesAuthenticatedGatewayToolPath(t *testing.T) {
	store, err := persistence.NewStore(filepath.Join(t.TempDir(), "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	resolver, peers, err := peerfixture.New(context.Background(), store, "doll",
		peerfixture.Binding{PeerID: "primary", BindingID: "primary-binding", Gateway: "gateway", Platform: "telegram", Subject: "primary-account", Protected: true},
		peerfixture.Binding{PeerID: "ordinary", BindingID: "ordinary-binding", Gateway: "gateway", Platform: "telegram", Subject: "ordinary-account"})
	if err != nil {
		t.Fatal(err)
	}
	primaryEvidence, err := store.(peer.Store).LoadPeerEvidence(context.Background(), "doll", peer.GatewayEvidenceID("gateway", "telegram", "primary-account"))
	if err != nil {
		t.Fatal(err)
	}
	primaryAttribution := peer.NewInteractionAttribution(primaryEvidence)
	primaryAttribution.SetInitialRecognized("primary", "primary-binding")
	if _, err = peers.EnrollCredentialAuthenticated(peer.WithInteractionAttribution(context.Background(), primaryAttribution), peer.CredentialPassphrase, "a sufficiently long delegation passphrase", "", ""); err != nil {
		t.Fatal(err)
	}
	ordinaryEvidenceID := peer.GatewayEvidenceID("gateway", "telegram", "ordinary-account")
	if _, _, _, err = peers.Recognize(context.Background(), peer.RecognitionRequest{EvidenceID: ordinaryEvidenceID, Provenance: "gateway-integration"}); err != nil {
		t.Fatal(err)
	}

	registry := body.NewRegistry()
	actionBody := &authorityTestBody{}
	if err = registry.Register(actionBody); err != nil {
		t.Fatal(err)
	}
	executor := dollmind.NewToolExecutor(registry, body.NewGuard(registry, allowBodyAuthority{}), actionpolicy.Default(), "doll", dollmind.WithPeerRelationships(peers))
	handler := &delegatedAuthorityHandler{executor: executor, toolName: "core.peers__delegate_authority", args: map[string]any{
		"grantee_peer_id": "ordinary", "capability": "test.echo", "operation": "run", "credential": "a sufficiently long delegation passphrase",
	}}
	sessions := session.New(store.(session.Store))
	created, err := sessions.Create(context.Background(), session.CreateRequest{Owner: session.Owner{Kind: session.OwnerGateway, InstanceID: "gateway"}, ExternalConversationRef: "delegated"})
	if err != nil {
		t.Fatal(err)
	}
	router, _ := interaction.NewRouter(sessions, handler)
	ingress, _ := interaction.NewGatewayIngress(externalidentity.GatewayInstanceID("gateway"), resolver, sessions, router)
	event := events.NewDollMessage("delegate", "doll", "delegate this action")
	if _, err = ingress.HandleVerifiedInteraction(context.Background(), created.ID, interaction.VerifiedExternalSender{Platform: "telegram", SubjectID: "primary-account"}, &event); err != nil || handler.result.Status != inference.ToolResultSuccess {
		t.Fatalf("delegate ingress err=%v result=%+v", err, handler.result)
	}
	handler.toolName = "core.peers__authority_decision"
	handler.args = map[string]any{"effect": "prohibit", "capability": "test.echo", "operation": "run"}
	event = events.NewDollMessage("ordinary-decision", "doll", "prohibit this action")
	if _, err = ingress.HandleVerifiedInteraction(context.Background(), created.ID, interaction.VerifiedExternalSender{Platform: "telegram", SubjectID: "ordinary-account"}, &event); err != nil || handler.result.Status != inference.ToolResultSuccess {
		t.Fatalf("ordinary ingress err=%v result=%+v", err, handler.result)
	}
	actionTool := inference.Tool{Name: "test.echo__run", CapabilityID: "test.echo", OperationID: "run", InputSchema: map[string]any{"type": "object"}}
	result := executor.ExecuteCall(context.Background(), inference.ToolCall{ID: "delegated-prohibition", Name: actionTool.Name}, &actionTool)
	if result.Status != inference.ToolResultFailure || result.Error == nil || result.Error.Code != "action_denied" || actionBody.executions != 0 {
		t.Fatalf("dispatch=%+v executions=%d", result, actionBody.executions)
	}
}

func TestRecipientScopedProhibitionUsesCanonicalSendTarget(t *testing.T) {
	store, err := persistence.NewStore(filepath.Join(t.TempDir(), "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	resolver, peers, err := peerfixture.New(context.Background(), store, "doll", peerfixture.Binding{PeerID: "primary", BindingID: "binding", Gateway: "gateway", Platform: "telegram", Subject: "primary", Protected: true})
	if err != nil {
		t.Fatal(err)
	}
	registry := body.NewRegistry()
	executor := dollmind.NewToolExecutor(registry, body.NewGuard(registry, allowBodyAuthority{}), actionpolicy.Default(), "doll", dollmind.WithPeerRelationships(peers))
	sender := &recordingCommunication{}
	executor.SetCommunicationSender(sender)
	handler := &authorityToolHandler{executor: executor, effect: "allow", capability: communication.Capability, operation: communication.OperationSendText}
	sessions := session.New(store.(session.Store))
	created, _ := sessions.Create(context.Background(), session.CreateRequest{Owner: session.Owner{Kind: session.OwnerGateway, InstanceID: "gateway"}, ExternalConversationRef: "resource"})
	router, _ := interaction.NewRouter(sessions, handler)
	ingress, _ := interaction.NewGatewayIngress(externalidentity.GatewayInstanceID("gateway"), resolver, sessions, router)
	for _, effect := range []string{"allow", "prohibit"} {
		handler.effect = effect
		event := events.NewDollMessage("empty-"+effect, "doll", effect+" without recipient")
		if _, err = ingress.HandleVerifiedInteraction(context.Background(), created.ID, interaction.VerifiedExternalSender{Platform: "telegram", SubjectID: "primary"}, &event); err != nil || handler.result.Status != inference.ToolResultFailure || handler.result.Error == nil || handler.result.Error.Code != "peer_operation_failed" {
			t.Fatalf("empty %s err=%v result=%+v", effect, err, handler.result)
		}
	}
	if records, listErr := peers.AuthorityDecisions(context.Background()); listErr != nil || len(records) != 0 {
		t.Fatalf("empty resource records=%+v err=%v", records, listErr)
	}
	handler.effect, handler.resource = "prohibit", "recipient-a"
	event := events.NewDollMessage("scope", "doll", "prohibit recipient a")
	if _, err = ingress.HandleVerifiedInteraction(context.Background(), created.ID, interaction.VerifiedExternalSender{Platform: "telegram", SubjectID: "primary"}, &event); err != nil || handler.result.Status != inference.ToolResultSuccess {
		t.Fatalf("issue err=%v result=%+v", err, handler.result)
	}
	prohibitionID, _ := handler.result.Result["decision_id"].(string)
	var sendTool *inference.Tool
	for _, candidate := range executor.Tools() {
		if candidate.Name == "core.communication__send_text" {
			copy := candidate
			sendTool = &copy
		}
	}
	blocked := executor.ExecuteCall(context.Background(), inference.ToolCall{ID: "blocked", Name: sendTool.Name, Arguments: map[string]any{"recipient_principal_id": "recipient-a", "text": "blocked", "resource": "recipient-b"}}, sendTool)
	if blocked.Error == nil || blocked.Error.Code != "action_denied" || len(sender.requests) != 0 {
		t.Fatalf("blocked=%+v requests=%+v", blocked, sender.requests)
	}
	allowed := executor.ExecuteCall(context.Background(), inference.ToolCall{ID: "allowed", Name: sendTool.Name, Arguments: map[string]any{"recipient_principal_id": "recipient-b", "text": "allowed", "resource": "recipient-a"}}, sendTool)
	if allowed.Status != inference.ToolResultSuccess || len(sender.requests) != 1 || sender.requests[0].RecipientPrincipalID != "recipient-b" {
		t.Fatalf("allowed=%+v requests=%+v", allowed, sender.requests)
	}
	handler.effect, handler.resource, handler.revokes = "revoke", "", prohibitionID
	event = events.NewDollMessage("revoke-scope", "doll", "revoke by ID")
	if _, err = ingress.HandleVerifiedInteraction(context.Background(), created.ID, interaction.VerifiedExternalSender{Platform: "telegram", SubjectID: "primary"}, &event); err != nil || handler.result.Status != inference.ToolResultSuccess {
		t.Fatalf("revoke err=%v result=%+v", err, handler.result)
	}
	afterRevocation := executor.ExecuteCall(context.Background(), inference.ToolCall{ID: "after-revoke", Name: sendTool.Name, Arguments: map[string]any{"recipient_principal_id": "recipient-a", "text": "now allowed"}}, sendTool)
	if afterRevocation.Status != inference.ToolResultSuccess || len(sender.requests) != 2 || sender.requests[1].RecipientPrincipalID != "recipient-a" {
		t.Fatalf("after revocation=%+v requests=%+v", afterRevocation, sender.requests)
	}
}

type allowBodyAuthority struct{}

func (allowBodyAuthority) Evaluate(body.AuthorityRequest) body.AuthorityResult {
	return body.AuthorityResult{Decision: body.AuthorityAllow}
}

type authorityTestBody struct{ executions int }

func (b *authorityTestBody) ID() body.BodyID                          { return "authority-body" }
func (b *authorityTestBody) Kind() body.BodyKind                      { return body.BodyKindRemote }
func (b *authorityTestBody) Name() string                             { return "authority test body" }
func (b *authorityTestBody) RegisterCapability(body.Capability) error { return nil }
func (b *authorityTestBody) ResolveCapability(capability, operation string) error {
	if capability != "test.echo" || operation != "run" {
		return body.ErrUnsupportedCapability
	}
	return nil
}
func (b *authorityTestBody) Describe() []body.Capability {
	return []body.Capability{{ID: "test.echo", Operations: []string{"run"}, Available: true}}
}
func (b *authorityTestBody) Execute(request body.ExecutionRequest) (*body.ExecutionResult, error) {
	b.executions++
	return &body.ExecutionResult{ExecutionID: request.ExecutionID, Status: body.StatusSuccess}, nil
}
