package dollmind

import (
	"context"
	"time"

	cognitiveexecution "github.com/Neon-Dolls/neondoll/Core/CognitiveExecution"
	inference "github.com/Neon-Dolls/neondoll/Core/Inference"
)

const cognitionCapability = "core.cognition"
const cognitionOperationReflect = "reflect"

func reflectionRequestTool() inference.Tool {
	return inference.Tool{
		Name:         cognitionCapability + inference.ToolNameDelimiter + cognitionOperationReflect,
		Description:  "Initiate bounded L3 experiential Reflection directly from an ordinary Interaction when reconsideration is genuinely warranted. This is optional cognition, not authorization or a required post-action step.",
		CapabilityID: cognitionCapability, OperationID: cognitionOperationReflect,
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{
			"reason": map[string]any{"type": "string"}, "context": map[string]any{"type": "string"},
		}, "required": []string{"reason"}},
	}
}

func (executor *ToolExecutor) requestReflection(ctx context.Context, correlation cognitiveexecution.ToolCorrelation, call inference.ToolCall) inference.ToolResult {
	if correlation.Purpose != inference.PurposeRespond {
		return failureResult(call.ID, "reflection_entry_unavailable", "use the existing Orient/Plan reflection decision at this cognitive boundary")
	}
	reason, contextText := stringValue(call.Arguments["reason"]), stringValue(call.Arguments["context"])
	if reason == "" {
		return failureResult(call.ID, "invalid_arguments", "a non-empty reflection reason is required")
	}
	signal, err := NewReflectionSignal(ReflectionSourceDoll, reason, contextText, time.Now().UTC())
	if err != nil {
		return failureResult(call.ID, "invalid_reflection", err.Error())
	}
	signal.IntentionID = correlation.IntentionID
	signal.Evidence = executor.reflectiveEvidence()
	outcome, err := executor.reflectionRequester.EnterReflection(ctx, signal)
	if err != nil {
		return failureResult(call.ID, "reflection_failed", err.Error())
	}
	return inference.ToolResult{ToolCallID: call.ID, Status: inference.ToolResultSuccess, Result: map[string]any{
		"reflection": outcome.Content, "intention_id": outcome.IntentionID, "signal_id": outcome.Signal.ID,
	}}
}
