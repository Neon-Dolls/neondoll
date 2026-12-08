package interaction_test

import (
	"context"
	"path/filepath"
	"testing"

	actionpolicy "github.com/Neon-Dolls/neondoll/Core/ActionPolicy"
	body "github.com/Neon-Dolls/neondoll/Core/Body"
	dollmind "github.com/Neon-Dolls/neondoll/Core/DollMind"
	externalidentity "github.com/Neon-Dolls/neondoll/Core/ExternalIdentity"
	inference "github.com/Neon-Dolls/neondoll/Core/Inference"
	interaction "github.com/Neon-Dolls/neondoll/Core/Interaction"
	persistence "github.com/Neon-Dolls/neondoll/Core/Persistence"
	session "github.com/Neon-Dolls/neondoll/Core/Session"
	"github.com/Neon-Dolls/neondoll/DollLink/Events"
	"github.com/Neon-Dolls/neondoll/test/peerfixture"
)

type authorityToolHandler struct {
	executor *dollmind.ToolExecutor
	result   inference.ToolResult
	effect   string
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
	h.result = h.executor.ExecuteCall(ctx, inference.ToolCall{ID: "authority", Name: tool.Name, Arguments: map[string]any{"effect": h.effect, "capability": "test.echo", "operation": "run"}}, tool)
	response := events.NewResponse(event.ID, event.DollID, "authority processed")
	return &response, nil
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
