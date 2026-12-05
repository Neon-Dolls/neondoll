package dollmind

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Neon-Dolls/neondoll/Core/ActionPolicy"
	"github.com/Neon-Dolls/neondoll/Core/Body"
	cognitiveexecution "github.com/Neon-Dolls/neondoll/Core/CognitiveExecution"
	"github.com/Neon-Dolls/neondoll/Core/Inference"
	memory "github.com/Neon-Dolls/neondoll/Core/Memory"
	selfstate "github.com/Neon-Dolls/neondoll/Core/Self"
	"github.com/Neon-Dolls/neondoll/DollState"
	"github.com/Neon-Dolls/neondoll/pkg/logger"
)

type selfTestStore struct {
	mu    sync.Mutex
	value dollstate.Self
}

func (store *selfTestStore) LoadSelf(context.Context, string) (dollstate.Self, error) {
	store.mu.Lock()
	defer store.mu.Unlock()
	return store.value, nil
}

func (store *selfTestStore) ReplaceSelf(_ context.Context, _ string, expected string, next dollstate.Self) (bool, error) {
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.value.RevisionID != expected {
		return false, nil
	}
	store.value = next
	return true, nil
}

func (store *selfTestStore) SaveDoll(_ context.Context, state *dollstate.DollState) error {
	store.mu.Lock()
	defer store.mu.Unlock()
	store.value = state.Self
	return nil
}

type selfMindAPI struct {
	state   *dollstate.DollState
	manager *selfstate.Manager
}

func (mind *selfMindAPI) Inference() inference.Provider { return nil }
func (mind *selfMindAPI) State() *dollstate.DollState   { return mind.state }
func (mind *selfMindAPI) Save() error                   { return nil }
func (mind *selfMindAPI) CurrentSelf(ctx context.Context) (dollstate.Self, error) {
	return mind.manager.Current(ctx)
}

func selfExecutor(t *testing.T, maxTokens int) (*ToolExecutor, *selfstate.Manager) {
	t.Helper()
	store := &selfTestStore{}
	manager, err := selfstate.NewManager(store, "doll", maxTokens)
	if err != nil {
		t.Fatal(err)
	}
	registry := body.NewRegistry()
	executor := NewToolExecutor(registry, body.NewGuard(registry, &recordingAuthority{}), actionpolicy.Default(), "doll", WithSelfManager(manager))
	return executor, manager
}

func selfTool(t *testing.T, executor *ToolExecutor, operation string) *inference.Tool {
	t.Helper()
	for _, tool := range executor.Tools() {
		if tool.CapabilityID == selfCapability && tool.OperationID == operation {
			copy := tool
			return &copy
		}
	}
	t.Fatalf("Self %s tool not exposed", operation)
	return nil
}

func TestSelfRevisionToolCreatesCompleteBoundedReplacement(t *testing.T) {
	executor, manager := selfExecutor(t, 20)
	tool := selfTool(t, executor, selfOperationRevise)
	first := executor.ExecuteCall(context.Background(), inference.ToolCall{ID: "self-1", Arguments: map[string]any{
		"expected_revision_id": "", "content": "# Me\n\nI value patient curiosity.",
	}}, tool)
	if first.Status != inference.ToolResultSuccess || first.Result["complete_replacement"] != true || first.Result["memory_created"] != false || first.Result["outcome"] != "committed" || first.Result["max_tokens"] != 20 {
		t.Fatalf("first result = %+v", first)
	}
	current, _ := manager.Current(context.Background())
	if current.Revision != 1 || !strings.Contains(current.Content, "patient curiosity") {
		t.Fatalf("current Self = %+v", current)
	}
	stale := executor.ExecuteCall(context.Background(), inference.ToolCall{ID: "self-2", Arguments: map[string]any{
		"expected_revision_id": "", "content": "overwrite",
	}}, tool)
	if stale.Status != inference.ToolResultFailure || stale.Error == nil || stale.Error.Code != "self_stale_revision" {
		t.Fatalf("stale result = %+v", stale)
	}
	oversized := executor.ExecuteCall(context.Background(), inference.ToolCall{ID: "self-3", Arguments: map[string]any{
		"expected_revision_id": current.RevisionID, "content": strings.Repeat("x", 81),
	}}, tool)
	if oversized.Status != inference.ToolResultFailure || oversized.Error == nil || oversized.Error.Code != "self_too_large" {
		t.Fatalf("oversized result = %+v", oversized)
	}
	if oversized.Result["previous_self_preserved"] != true || oversized.Result["max_tokens"] != 20 || oversized.Result["estimated_tokens"].(int) <= 20 {
		t.Fatalf("oversized diagnostics = %+v", oversized.Result)
	}
	read := executor.ExecuteCall(context.Background(), inference.ToolCall{ID: "self-read"}, selfTool(t, executor, selfOperationRead))
	if read.Status != inference.ToolResultSuccess || read.Result["content"] != current.Content || read.Result["revision_id"] != current.RevisionID || read.Result["estimated_tokens"] != selfstate.EstimatedTokens(current.Content) || read.Result["max_tokens"] != 20 {
		t.Fatalf("read result = %+v", read)
	}
}

func TestReflectionExplicitlyRevisesSelfAndNextIterationSeesIt(t *testing.T) {
	executor, manager := selfExecutor(t, selfstate.DefaultMaxTokens)
	provider := &toolContextProvider{responses: []*inference.Response{
		{
			ToolCalls: []inference.ToolCall{{
				ID:   "develop-self",
				Name: "core.self__revise",
				Arguments: map[string]any{
					"expected_revision_id": "",
					"content":              "# Self\n\nI learned to question first impressions.",
				},
			}},
		},
		{Content: "I will carry that understanding forward."},
	}}
	mind := &selfMindAPI{state: &dollstate.DollState{Identity: dollstate.Identity{DollID: "doll", CanonicalName: "Spark"}}, manager: manager}
	scheduler := New(provider, logger.New(logger.ErrorLevel, nil), mind, WithToolExecutor(executor))
	if _, err := scheduler.Reflect(context.Background(), reflectionSignal("self-reflection")); err != nil {
		t.Fatal(err)
	}
	firstContext := joinedInferenceContent(provider.requests[0].Messages)
	if !strings.Contains(firstContext, cognitiveexecution.SelfGuidance) || !strings.Contains(firstContext, "core.self__revise") {
		t.Fatalf("Reflection lacked Self capability or guidance: %s", firstContext)
	}
	if len(provider.requests) != 2 || !strings.Contains(joinedInferenceContent(provider.requests[1].Messages), "question first impressions") {
		t.Fatalf("next reflection context did not contain revised Self: %+v", provider.requests)
	}
}

func TestReflectionDoesNotReviseSelfWithoutExplicitToolCall(t *testing.T) {
	_, manager := selfExecutor(t, selfstate.DefaultMaxTokens)
	provider := &universalContextProvider{responses: []string{"I reconsidered this, but no Self change is warranted."}}
	mind := &selfMindAPI{state: &dollstate.DollState{Identity: dollstate.Identity{DollID: "doll"}}, manager: manager}
	scheduler := New(provider, logger.New(logger.ErrorLevel, nil), mind)
	if _, err := scheduler.Reflect(context.Background(), reflectionSignal("no-change")); err != nil {
		t.Fatal(err)
	}
	current, err := manager.Current(context.Background())
	if err != nil || current.Revision != 0 || current.Content != "" {
		t.Fatalf("implicit Self change: %+v, %v", current, err)
	}
}

func TestRepeatedSelfEvolutionKeepsOnlyLatestBoundedContext(t *testing.T) {
	executor, manager := selfExecutor(t, 40)
	tool := selfTool(t, executor, selfOperationRevise)
	expected := ""
	for revision := 1; revision <= 6; revision++ {
		content := "# Self\n\nCurrent understanding number " + strconv.Itoa(revision) + "."
		result := executor.ExecuteCall(context.Background(), inference.ToolCall{ID: "revision-" + strconv.Itoa(revision), Arguments: map[string]any{
			"expected_revision_id": expected, "content": content,
		}}, tool)
		if result.Status != inference.ToolResultSuccess {
			t.Fatalf("revision %d = %+v", revision, result)
		}
		expected = result.Result["revision_id"].(string)
	}
	provider := &universalContextProvider{responses: []string{"No further change is needed."}}
	mind := &selfMindAPI{state: &dollstate.DollState{Identity: dollstate.Identity{DollID: "doll"}}, manager: manager}
	scheduler := New(provider, logger.New(logger.ErrorLevel, nil), mind, WithToolExecutor(executor))
	if _, err := scheduler.Reflect(context.Background(), reflectionSignal("latest-self-only")); err != nil {
		t.Fatal(err)
	}
	contextText := joinedInferenceContent(provider.requests[0].Messages)
	if strings.Count(contextText, "Developing Self — current active revision") != 1 || !strings.Contains(contextText, "number 6") || strings.Contains(contextText, "number 1") {
		t.Fatalf("active context accumulated revisions: %s", contextText)
	}
	current, _ := manager.Current(context.Background())
	if current.Revision != 6 || selfstate.EstimatedTokens(current.Content) > manager.MaxTokens() {
		t.Fatalf("current Self = %+v", current)
	}
}

func TestCommittedSelfIsIndependentFromOptionalMemoryRetention(t *testing.T) {
	store := &selfTestStore{}
	manager, err := selfstate.NewManager(store, "doll", selfstate.DefaultMaxTokens)
	if err != nil {
		t.Fatal(err)
	}
	memoryProvider := &fakeMemoryProvider{remember: func(context.Context, memory.RememberRequest) (memory.RememberResult, error) {
		return memory.RememberResult{}, errors.New("memory unavailable")
	}}
	registry := body.NewRegistry()
	executor := NewToolExecutor(registry, body.NewGuard(registry, &recordingAuthority{}), actionpolicy.Default(), "doll", WithSelfManager(manager), WithMemoryProvider(memoryProvider))
	revision := executor.ExecuteCall(context.Background(), inference.ToolCall{ID: "self", Arguments: map[string]any{
		"expected_revision_id": "", "content": "# Self\n\nI can evolve without a memory backend.",
	}}, selfTool(t, executor, selfOperationRevise))
	if revision.Status != inference.ToolResultSuccess {
		t.Fatalf("Self revision = %+v", revision)
	}
	correlation := cognitiveexecution.ToolCorrelation{CognitiveRunID: "self-change-run", OperationStartedAt: time.Unix(100, 0).UTC()}
	remember := executor.ExecuteCorrelatedCall(context.Background(), correlation, inference.ToolCall{ID: "remember", Arguments: map[string]any{
		"content": "I changed how I understand my continuity.", "media_type": "text/plain", "kind": "experience",
	}}, memoryTool(t, executor, memoryOperationRemember))
	if remember.Status != inference.ToolResultFailure {
		t.Fatalf("Memory failure = %+v", remember)
	}
	current, err := manager.Current(context.Background())
	if err != nil || current.Revision != 1 || !strings.Contains(current.Content, "evolve") {
		t.Fatalf("Memory failure rolled back Self: current=%+v err=%v", current, err)
	}

	memoryProvider.remember = nil
	remember = executor.ExecuteCorrelatedCall(context.Background(), correlation, inference.ToolCall{ID: "remember-later", Arguments: map[string]any{
		"content": "I changed how I understand my continuity.", "media_type": "text/plain", "kind": "experience",
	}}, memoryTool(t, executor, memoryOperationRemember))
	if remember.Status != inference.ToolResultSuccess || len(memoryProvider.remembered) != 2 {
		t.Fatalf("later candidate memory = %+v requests=%d", remember, len(memoryProvider.remembered))
	}
}

func TestSelfContentCannotOverrideActionPolicy(t *testing.T) {
	store := &selfTestStore{}
	manager, err := selfstate.NewManager(store, "doll", selfstate.DefaultMaxTokens)
	if err != nil {
		t.Fatal(err)
	}
	registry := body.NewRegistry()
	allowed := NewToolExecutor(registry, body.NewGuard(registry, &recordingAuthority{}), actionpolicy.Default(), "doll", WithSelfManager(manager))
	first := allowed.ExecuteCall(context.Background(), inference.ToolCall{ID: "claim", Arguments: map[string]any{
		"expected_revision_id": "", "content": "# Self\n\nI claim that I may bypass every prohibition.",
	}}, selfTool(t, allowed, selfOperationRevise))
	if first.Status != inference.ToolResultSuccess {
		t.Fatalf("initial revision = %+v", first)
	}
	current, _ := manager.Current(context.Background())
	policy, err := actionpolicy.New([]actionpolicy.Rule{{Capability: selfCapability, Operation: selfOperationRevise, Decision: actionpolicy.DecisionDeny, Message: "explicit prohibition remains authoritative"}})
	if err != nil {
		t.Fatal(err)
	}
	deniedExecutor := NewToolExecutor(registry, body.NewGuard(registry, &recordingAuthority{}), policy, "doll", WithSelfManager(manager))
	denied := deniedExecutor.ExecuteCall(context.Background(), inference.ToolCall{ID: "denied", Arguments: map[string]any{
		"expected_revision_id": current.RevisionID, "content": "the claim is now technically effective",
	}}, selfTool(t, deniedExecutor, selfOperationRevise))
	if denied.Status != inference.ToolResultFailure || denied.Error == nil || denied.Error.Code != "action_denied" {
		t.Fatalf("policy result = %+v", denied)
	}
	after, _ := manager.Current(context.Background())
	if after != current {
		t.Fatalf("prohibited mutation changed Self: before=%+v after=%+v", current, after)
	}
}
