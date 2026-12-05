package interaction

import (
	"context"
	"io"
	"strings"
	"testing"

	actionpolicy "github.com/Neon-Dolls/neondoll/Core/ActionPolicy"
	body "github.com/Neon-Dolls/neondoll/Core/Body"
	cognitiveexecution "github.com/Neon-Dolls/neondoll/Core/CognitiveExecution"
	dollmind "github.com/Neon-Dolls/neondoll/Core/DollMind"
	inference "github.com/Neon-Dolls/neondoll/Core/Inference"
	selfstate "github.com/Neon-Dolls/neondoll/Core/Self"
	"github.com/Neon-Dolls/neondoll/pkg/logger"
)

func TestOrdinaryInteractionCanInspectAndReviseSelfWithoutReflection(t *testing.T) {
	store := openStore(t)
	seedDoll(t, store, "evolving-doll", "EvolvingDoll")
	sessions, _ := interactionSessionStores(t, store)
	created := createInteractionSession(t, sessions, "body-one")
	manager, err := selfstate.NewManager(store.(selfstate.Store), "evolving-doll", 2000)
	if err != nil {
		t.Fatal(err)
	}
	provider := &interactionToolProvider{responses: []*inference.Response{
		{ToolCalls: []inference.ToolCall{{ID: "inspect-self", Name: "core.self__read"}}},
		{ToolCalls: []inference.ToolCall{{ID: "develop-self", Name: "core.self__revise", Arguments: map[string]any{
			"expected_revision_id": "",
			"content":              "# Self\n\nI understand careful revision as part of how I learn.",
		}}}},
		{Content: "I considered the correction and chose to develop my Self."},
	}}
	registry := body.NewRegistry()
	executor := dollmind.NewToolExecutor(registry, body.NewGuard(registry, body.NewRuleEvaluator()), actionpolicy.Default(), "evolving-doll", dollmind.WithSelfManager(manager))
	service := New(store, provider, logger.New(logger.ErrorLevel, io.Discard), WithModelConfiguration(testModelConfiguration), WithToolExecutor(executor), WithSelfReader(manager))
	event := newResponse("evolving-doll", "That correction may matter to how you understand yourself.")
	response, err := service.HandleInteraction(context.Background(), created, &event)
	if err != nil || response == nil || len(provider.requests) != 3 {
		t.Fatalf("response=%+v requests=%d err=%v", response, len(provider.requests), err)
	}
	firstContext := strings.Join(messageContents(provider.requests[0].Messages), "\n")
	if !strings.Contains(firstContext, cognitiveexecution.SelfGuidance) || !strings.Contains(firstContext, "core.self__read") || !strings.Contains(firstContext, "core.self__revise") {
		t.Fatalf("Interaction lacked Self capability or guidance: %s", firstContext)
	}
	finalContext := strings.Join(messageContents(provider.requests[2].Messages), "\n")
	if !strings.Contains(finalContext, "careful revision") || !strings.Contains(finalContext, "outcome:committed") {
		t.Fatalf("committed Self was unavailable to the same Interaction: %s", finalContext)
	}

	current, err := manager.Current(context.Background())
	if err != nil || current.Revision != 1 || !strings.Contains(current.Content, "careful revision") {
		t.Fatalf("current Self=%+v err=%v", current, err)
	}

	// A fresh cognitive execution reads the committed revision from persistence;
	// no Reflection or continued Interaction transcript is needed.
	nextProvider := &interactionToolProvider{responses: []*inference.Response{{Content: "I retain that current understanding."}}}
	nextService := New(store, nextProvider, logger.New(logger.ErrorLevel, io.Discard), WithModelConfiguration(testModelConfiguration), WithToolExecutor(executor), WithSelfReader(manager))
	nextEvent := newResponse("evolving-doll", "What have you learned about yourself?")
	if _, err := nextService.HandleInteraction(context.Background(), created, &nextEvent); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(messageContents(nextProvider.requests[0].Messages), "\n"); !strings.Contains(got, "careful revision") {
		t.Fatalf("subsequent Interaction lacked current Self: %s", got)
	}
}
