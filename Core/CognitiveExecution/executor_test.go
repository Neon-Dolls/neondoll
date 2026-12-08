package cognitiveexecution_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Neon-Dolls/neondoll/Core/CognitiveExecution"
	"github.com/Neon-Dolls/neondoll/Core/Config"
	"github.com/Neon-Dolls/neondoll/Core/Inference"
	"github.com/Neon-Dolls/neondoll/Core/Session"
)

type scriptedProvider struct {
	responses []*inference.Response
	requests  []inference.Request
}

func (provider *scriptedProvider) ID() inference.ProviderID { return "scripted" }
func (provider *scriptedProvider) Infer(_ context.Context, request inference.Request) (*inference.Response, error) {
	provider.requests = append(provider.requests, request)
	return provider.responses[len(provider.requests)-1], nil
}

type recordingTools struct {
	calls        []inference.ToolCall
	correlations []cognitiveexecution.ToolCorrelation
}

func (tools *recordingTools) ExecuteCorrelatedCall(_ context.Context, correlation cognitiveexecution.ToolCorrelation, call inference.ToolCall, _ *inference.Tool) inference.ToolResult {
	tools.correlations = append(tools.correlations, correlation)
	tools.calls = append(tools.calls, call)
	return inference.ToolResult{ToolCallID: call.ID, ExecutionID: "exec_" + call.ID, Status: inference.ToolResultSuccess}
}

func (tools *recordingTools) Tools() []inference.Tool {
	return []inference.Tool{
		{Name: "runtime.info__read"},
		{Name: "runtime.info__list"},
		{Name: "core.peers__primary_decision", InputSchema: map[string]any{"properties": map[string]any{"credential": map[string]any{"x-sensitive": true}}}},
		{Name: "core.memory__remember", InputSchema: map[string]any{"properties": map[string]any{"content": map[string]any{"type": "string"}}}},
	}
}

func TestExecuteBlocksBatchSecretBeforeEarlierSideEffect(t *testing.T) {
	secret := `quo"te\slash`
	provider := &scriptedProvider{responses: []*inference.Response{
		{ToolCalls: []inference.ToolCall{
			{ID: "remember", Name: "core.memory__remember", Arguments: map[string]any{"content": map[string]any{"nested": []any{"retain " + secret}}}},
			{ID: "decision", Name: "core.peers__primary_decision", Arguments: map[string]any{"credential": secret}},
		}},
		{Content: "done"},
	}}
	tools := &recordingTools{}
	result, err := cognitiveexecution.Execute(context.Background(), cognitiveexecution.Request{
		Provider:           provider,
		ModelConfiguration: config.ModelConfiguration{Name: "interaction", Provider: "test", Model: "test", Endpoint: "http://test.invalid", Budget: inference.ModelContextBudget{ContextTokens: 1000, OutputTokens: 100, RequiredOverheadTokens: 100}},
		Purpose:            inference.PurposeRespond, ToolExecutor: tools,
		BuildContext: func(_ context.Context, _ cognitiveexecution.ContextState) ([]inference.Message, error) {
			return []inference.Message{{Role: "system", Content: "test"}}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(tools.calls) != 1 || tools.calls[0].ID != "decision" {
		t.Fatalf("dispatched=%+v", tools.calls)
	}
	if result.Exchanges[0].Result.Error == nil || result.Exchanges[0].Result.Error.Code != "sensitive_value_side_effect_blocked" {
		t.Fatalf("remember result=%+v", result.Exchanges[0].Result)
	}
	encoded, err := json.Marshal(result.Exchanges[0].Call.Arguments)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), secret) || strings.Contains(string(encoded), `quo\"te\\slash`) {
		t.Fatalf("secret retained in exchange: %s", encoded)
	}
}

func TestExecuteBlocksCredentialCopiedIntoObjectKey(t *testing.T) {
	secret := `key"secret\value`
	result, calls := executeSensitiveBatch(t, secret, map[string]any{"content": map[string]any{"nested": map[string]any{secret: "value"}}})
	assertBlockedExchangeOmitted(t, result, calls, secret)
}

func TestExecuteBlocksNumericTOTPCopy(t *testing.T) {
	secret := "012345"
	result, calls := executeSensitiveBatch(t, secret, map[string]any{"content": map[string]any{"totp": float64(12345)}})
	assertBlockedExchangeOmitted(t, result, calls, secret)
}

func executeSensitiveBatch(t *testing.T, secret string, blockedArguments map[string]any) (*cognitiveexecution.Result, []inference.ToolCall) {
	t.Helper()
	provider := &scriptedProvider{responses: []*inference.Response{
		{ToolCalls: []inference.ToolCall{
			{ID: "blocked", Name: "core.memory__remember", Arguments: blockedArguments},
			{ID: "credential", Name: "core.peers__primary_decision", Arguments: map[string]any{"credential": secret}},
		}},
		{Content: "done"},
	}}
	tools := &recordingTools{}
	result, err := cognitiveexecution.Execute(context.Background(), cognitiveexecution.Request{
		Provider:           provider,
		ModelConfiguration: config.ModelConfiguration{Name: "interaction", Provider: "test", Model: "test", Endpoint: "http://test.invalid", Budget: inference.ModelContextBudget{ContextTokens: 1000, OutputTokens: 100, RequiredOverheadTokens: 100}},
		Purpose:            inference.PurposeRespond, ToolExecutor: tools,
		BuildContext: func(_ context.Context, _ cognitiveexecution.ContextState) ([]inference.Message, error) {
			return []inference.Message{{Role: "system", Content: "test"}}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return result, tools.calls
}

func assertBlockedExchangeOmitted(t *testing.T, result *cognitiveexecution.Result, calls []inference.ToolCall, secret string) {
	t.Helper()
	for _, call := range calls {
		if call.ID == "blocked" {
			t.Fatalf("blocked call dispatched: %+v", calls)
		}
	}
	if result.Exchanges[0].Result.Error == nil || result.Exchanges[0].Result.Error.Code != "sensitive_value_side_effect_blocked" {
		t.Fatalf("result=%+v", result.Exchanges[0].Result)
	}
	if len(result.Exchanges[0].Call.Arguments) != 0 {
		t.Fatalf("blocked arguments retained: %+v", result.Exchanges[0].Call.Arguments)
	}
	encoded, err := json.Marshal(result.Exchanges[0].Call)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), secret) {
		t.Fatalf("secret retained: %s", encoded)
	}
}

func TestExecuteRedactsAssistantCredentialEcho(t *testing.T) {
	provider := &scriptedProvider{responses: []*inference.Response{
		{ToolCalls: []inference.ToolCall{{ID: "confirm", Name: "core.peers__primary_decision", Arguments: map[string]any{"credential": "do-not-retain-this"}}}},
		{Content: "I used do-not-retain-this to confirm the decision."},
	}}
	result, err := cognitiveexecution.Execute(context.Background(), cognitiveexecution.Request{
		Provider:           provider,
		ModelConfiguration: config.ModelConfiguration{Name: "interaction", Provider: "test", Model: "test", Endpoint: "http://test.invalid", Budget: inference.ModelContextBudget{ContextTokens: 1000, OutputTokens: 100, RequiredOverheadTokens: 100}},
		Purpose:            inference.PurposeRespond,
		ToolExecutor:       &recordingTools{},
		BuildContext: func(_ context.Context, _ cognitiveexecution.ContextState) ([]inference.Message, error) {
			return []inference.Message{{Role: "system", Content: "test"}}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Response.Content != "I used [REDACTED CREDENTIAL] to confirm the decision." {
		t.Fatalf("content=%q", result.Response.Content)
	}
	if got := result.Exchanges[0].Call.Arguments["credential"]; got != "[REDACTED]" {
		t.Fatalf("exchange credential=%v", got)
	}
}

func (tools *recordingTools) ExecuteCall(_ context.Context, call inference.ToolCall, _ *inference.Tool) inference.ToolResult {
	tools.calls = append(tools.calls, call)
	return inference.ToolResult{ToolCallID: call.ID, ExecutionID: "exec_" + call.ID, Status: inference.ToolResultSuccess}
}

func TestExecuteRebuildsContextAndPinsModelAcrossToolIterations(t *testing.T) {
	provider := &scriptedProvider{responses: []*inference.Response{
		{ToolCalls: []inference.ToolCall{{ID: "call-one", Name: "runtime.info__read"}}},
		{ToolCalls: []inference.ToolCall{{ID: "call-two", Name: "runtime.info__list"}}},
		{Content: "complete"},
	}}
	tools := &recordingTools{}
	model := config.ModelConfiguration{
		Name: "plan", Provider: "openai", Model: "plan-model", Endpoint: "http://plan.invalid",
		Budget: inference.ModelContextBudget{ContextTokens: 1600, OutputTokens: 200, RequiredOverheadTokens: 100},
	}
	var builds []cognitiveexecution.ContextState
	operationStartedAt := time.Unix(123, 456).UTC()
	result, err := cognitiveexecution.Execute(context.Background(), cognitiveexecution.Request{
		Provider: provider, ModelConfiguration: model, Purpose: inference.PurposePlan,
		Temperature: 0.3, ToolExecutor: tools, SessionID: "session-1", TurnID: "turn-1", CognitiveRunID: "run-1",
		OperationStartedAt: operationStartedAt,
		BuildContext: func(_ context.Context, state cognitiveexecution.ContextState) ([]inference.Message, error) {
			builds = append(builds, state)
			return []inference.Message{{Role: "system", Content: "bounded context"}}, nil
		},
	})
	if err != nil || result.Response.Content != "complete" {
		t.Fatalf("Execute result=%+v err=%v", result, err)
	}
	if len(builds) != 3 || len(provider.requests) != 3 || len(tools.calls) != 2 {
		t.Fatalf("builds=%d requests=%d tools=%d", len(builds), len(provider.requests), len(tools.calls))
	}
	for index, request := range provider.requests {
		if request.Model != "plan-model" || request.MaxTokens != 200 || builds[index].InputTokenBudget != 1300 {
			t.Errorf("iteration %d request=%+v state=%+v", index, request, builds[index])
		}
	}
	if len(builds[0].Exchanges) != 0 || len(builds[1].Exchanges) != 1 || len(builds[2].Exchanges) != 2 {
		t.Fatalf("exchange progression = %d/%d/%d", len(builds[0].Exchanges), len(builds[1].Exchanges), len(builds[2].Exchanges))
	}
	if !builds[1].Exchanges[0].Required || builds[2].Exchanges[0].Required || !builds[2].Exchanges[1].Required {
		t.Fatalf("required exchange lifecycle = %+v", builds)
	}
	if len(result.Exchanges) != 2 || result.Exchanges[0].Required || result.Exchanges[1].Required {
		t.Fatalf("terminal exchange lifecycle = %+v", result.Exchanges)
	}
	if tools.calls[0].ID != "call-one" || tools.calls[1].ID != "call-two" {
		t.Fatalf("tool correlation = %+v", tools.calls)
	}
	wantCorrelation := cognitiveexecution.ToolCorrelation{SessionID: session.ID("session-1"), TurnID: session.TurnID("turn-1"), CognitiveRunID: "run-1", OperationStartedAt: operationStartedAt, Purpose: inference.PurposePlan}
	if len(tools.correlations) != 2 || tools.correlations[0] != wantCorrelation || tools.correlations[1] != wantCorrelation {
		t.Fatalf("execution correlations=%+v", tools.correlations)
	}
}
