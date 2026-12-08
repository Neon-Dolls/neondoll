package cognitiveexecution_test

import (
	cognitiveexecution "github.com/Neon-Dolls/neondoll/Core/CognitiveExecution"
	inference "github.com/Neon-Dolls/neondoll/Core/Inference"
	"testing"
)

func TestSensitiveToolArgumentsAreRedacted(t *testing.T) {
	tool := inference.Tool{InputSchema: map[string]any{"properties": map[string]any{"credential": map[string]any{"x-sensitive": true}, "operation": map[string]any{}}}}
	call := inference.ToolCall{Arguments: map[string]any{"credential": "secret", "operation": "release"}}
	got := cognitiveexecution.RedactSensitiveToolCall(call, &tool)
	if got.Arguments["credential"] != "[REDACTED]" || got.Arguments["operation"] != "release" {
		t.Fatalf("%+v", got.Arguments)
	}
	if call.Arguments["credential"] != "secret" {
		t.Fatal("mutated execution call")
	}
	values := cognitiveexecution.SensitiveToolValues(call, &tool)
	if len(values) != 1 || values[0] != "secret" {
		t.Fatalf("values=%v", values)
	}
}
