// Package cognitiveexecution owns Core's bounded multi-step inference loop.
// Context sources remain responsible for rebuilding their model-visible
// messages; the executor guarantees that rebuild occurs before every provider
// invocation and that one selected model configuration remains pinned for the
// complete execution.
package cognitiveexecution

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/Neon-Dolls/neondoll/Core/Config"
	"github.com/Neon-Dolls/neondoll/Core/Inference"
	"github.com/Neon-Dolls/neondoll/Core/Session"
)

const DefaultToolCallLimit = 10

// ToolExchange is one correlated provider call and Core execution result.
// Required is true until the exchange has been presented to a subsequent
// model invocation; context policies may then treat it as selectable history.
type ToolExchange struct {
	Call     inference.ToolCall
	Result   inference.ToolResult
	Required bool
}

// ContextState is the immutable input supplied for one fresh context build.
type ContextState struct {
	InputTokenBudget   int
	Tools              []inference.Tool
	Exchanges          []ToolExchange
	SharedInstructions []string
}

// ContextBuilder reconstructs bounded provider messages for one iteration.
type ContextBuilder func(context.Context, ContextState) ([]inference.Message, error)

// ToolExecutor is the existing authorized Body execution boundary consumed by
// the shared inference loop.
type ToolExecutor interface {
	Tools() []inference.Tool
	ExecuteCall(context.Context, inference.ToolCall, *inference.Tool) inference.ToolResult
}

type ToolCorrelation struct {
	SessionID          session.ID
	TurnID             session.TurnID
	CognitiveRunID     string
	IntentionID        string
	OperationStartedAt time.Time
	Purpose            inference.Purpose
}

// CorrelatedToolExecutor receives explicit Core lifecycle identities. The
// base ToolExecutor remains supported for non-Core/legacy callers.
type CorrelatedToolExecutor interface {
	ExecuteCorrelatedCall(context.Context, ToolCorrelation, inference.ToolCall, *inference.Tool) inference.ToolResult
}

// Request fixes all execution-wide choices before the first provider call.
type Request struct {
	Provider           inference.Provider
	ModelConfiguration config.ModelConfiguration
	Purpose            inference.Purpose
	Temperature        float64
	TurnID             session.TurnID
	SessionID          session.ID
	CognitiveRunID     string
	IntentionID        string
	OperationStartedAt time.Time
	BuildContext       ContextBuilder
	ToolExecutor       ToolExecutor
	MaxToolCalls       int
}

// Result returns the terminal provider response and the correlated exchanges
// consumed during this execution. Terminal exchanges are selectable context;
// none remains required after the provider has produced its final response.
type Result struct {
	Response        *inference.Response
	Exchanges       []ToolExchange
	SensitiveValues []string
}

// Execute runs one or more inference iterations until the provider returns a
// final response. It never re-resolves the provider, model, or budget.
func Execute(ctx context.Context, request Request) (*Result, error) {
	if request.Provider == nil || request.BuildContext == nil {
		return nil, fmt.Errorf("cognitive execution: provider and context builder are required")
	}
	if err := config.ValidateModelConfiguration(request.ModelConfiguration); err != nil {
		return nil, fmt.Errorf("cognitive execution: model configuration: %w", err)
	}
	inputTokenBudget, err := request.ModelConfiguration.Budget.InputTokens()
	if err != nil {
		return nil, fmt.Errorf("cognitive execution: model budget: %w", err)
	}

	limit := request.MaxToolCalls
	if limit <= 0 {
		limit = DefaultToolCallLimit
	}
	var (
		tools           []inference.Tool
		toolMap         map[string]*inference.Tool
		exchanges       []ToolExchange
		callCount       int
		sensitiveValues []string
	)
	if request.ToolExecutor != nil {
		tools = request.ToolExecutor.Tools()
		toolMap = make(map[string]*inference.Tool, len(tools))
		for index := range tools {
			toolMap[tools[index].Name] = &tools[index]
		}
	}
	operationStartedAt := request.OperationStartedAt
	if operationStartedAt.IsZero() {
		operationStartedAt = time.Now().UTC()
	} else {
		operationStartedAt = operationStartedAt.UTC()
	}

	for {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("cognitive execution cancelled: %w", err)
		}
		state := ContextState{
			InputTokenBudget:   inputTokenBudget,
			Tools:              append([]inference.Tool(nil), tools...),
			Exchanges:          append([]ToolExchange(nil), exchanges...),
			SharedInstructions: SharedInstructions(tools),
		}
		messages, err := request.BuildContext(ctx, state)
		if err != nil {
			return nil, fmt.Errorf("cognitive execution context: %w", err)
		}
		response, err := request.Provider.Infer(ctx, inference.Request{
			Model:       request.ModelConfiguration.Model,
			Messages:    messages,
			Temperature: request.Temperature,
			MaxTokens:   request.ModelConfiguration.Budget.OutputTokens,
			Purpose:     request.Purpose,
			TurnID:      request.TurnID,
		})
		if err != nil {
			return nil, fmt.Errorf("cognitive execution inference: %w", err)
		}
		if response == nil {
			return nil, fmt.Errorf("cognitive execution: provider returned nil response")
		}
		if len(response.ToolCalls) == 0 {
			for _, sensitive := range sensitiveValues {
				response.Content = strings.ReplaceAll(response.Content, sensitive, "[REDACTED CREDENTIAL]")
			}
			for index := range exchanges {
				exchanges[index].Required = false
			}
			return &Result{Response: response, Exchanges: exchanges, SensitiveValues: sensitiveValues}, nil
		}
		if request.ToolExecutor == nil {
			return nil, fmt.Errorf("cognitive execution: provider requested tools without an executor")
		}

		for index := range exchanges {
			exchanges[index].Required = false
		}
		// Discover every declared secret in the complete model-produced batch
		// before any tool can cause a write or outbound side effect. A secret may
		// be consumed only through its declared sensitive argument; copying it
		// into another argument or another tool call fails closed.
		batchSensitive := append([]string(nil), sensitiveValues...)
		for _, call := range response.ToolCalls {
			batchSensitive = append(batchSensitive, SensitiveToolValues(call, toolMap[call.Name])...)
		}
		for _, call := range response.ToolCalls {
			callCount++
			if callCount > limit {
				return nil, fmt.Errorf("cognitive execution: tool call limit (%d) exceeded", limit)
			}
			var result inference.ToolResult
			retainedCall, leaks := SanitizeToolCallSecrets(call, toolMap[call.Name], batchSensitive)
			if leaks {
				retainedCall.Arguments = nil
				result = inference.ToolResult{ToolCallID: call.ID, Status: inference.ToolResultFailure, Error: &inference.ToolError{Code: "sensitive_value_side_effect_blocked", Message: "recognized credential value cannot be retained or dispatched through another tool argument"}}
			} else if correlated, ok := request.ToolExecutor.(CorrelatedToolExecutor); ok {
				result = correlated.ExecuteCorrelatedCall(ctx, ToolCorrelation{
					SessionID: request.SessionID, TurnID: request.TurnID, CognitiveRunID: request.CognitiveRunID, IntentionID: request.IntentionID,
					OperationStartedAt: operationStartedAt,
					Purpose:            request.Purpose,
				}, call, toolMap[call.Name])
			} else {
				result = request.ToolExecutor.ExecuteCall(ctx, call, toolMap[call.Name])
			}
			sensitiveValues = append(sensitiveValues, SensitiveToolValues(call, toolMap[call.Name])...)
			exchanges = append(exchanges, ToolExchange{Call: retainedCall, Result: result, Required: true})
		}
	}
}

// ToolCallLeaksSensitiveValue reports whether a recognized batch secret is
// present outside this tool's explicitly sensitive fields.
func ToolCallLeaksSensitiveValue(call inference.ToolCall, tool *inference.Tool, sensitiveValues []string) bool {
	_, leaks := SanitizeToolCallSecrets(call, tool, sensitiveValues)
	return leaks
}

// SanitizeToolCallSecrets inspects decoded argument values rather than their
// JSON encoding. Declared sensitive fields are allowed and redacted. Copies in
// any other nested value are blocked and replaced before exchange retention.
func SanitizeToolCallSecrets(call inference.ToolCall, tool *inference.Tool, sensitiveValues []string) (inference.ToolCall, bool) {
	properties := map[string]any{}
	if tool != nil {
		properties, _ = tool.InputSchema["properties"].(map[string]any)
	}
	copyArgs := make(map[string]any, len(call.Arguments))
	leaks := false
	for key, value := range call.Arguments {
		_, keyLeaks := sanitizeDecodedString(key, sensitiveValues)
		leaks = leaks || keyLeaks
		property, _ := properties[key].(map[string]any)
		declared, _ := property["x-sensitive"].(bool)
		if declared {
			copyArgs[key] = "[REDACTED]"
			continue
		}
		copyArgs[key], declared = sanitizeDecodedValue(value, sensitiveValues)
		leaks = leaks || declared
	}
	call.Arguments = copyArgs
	return call, leaks
}

func sanitizeDecodedValue(value any, sensitiveValues []string) (any, bool) {
	switch decoded := value.(type) {
	case string:
		return sanitizeDecodedString(decoded, sensitiveValues)
	case []any:
		result, found := make([]any, len(decoded)), false
		for index := range decoded {
			var nested bool
			result[index], nested = sanitizeDecodedValue(decoded[index], sensitiveValues)
			found = found || nested
		}
		return result, found
	case map[string]any:
		result, found := make(map[string]any, len(decoded)), false
		for key, item := range decoded {
			safeKey, keyFound := sanitizeDecodedString(key, sensitiveValues)
			var nested bool
			result[safeKey], nested = sanitizeDecodedValue(item, sensitiveValues)
			found = found || keyFound || nested
		}
		return result, found
	default:
		if numeric, ok := decodedNumber(value); ok {
			for _, sensitive := range sensitiveValues {
				if numericCredentialMatch(numeric, sensitive) {
					return "[REDACTED CREDENTIAL]", true
				}
			}
		}
		return value, false
	}
}

func sanitizeDecodedString(value string, sensitiveValues []string) (string, bool) {
	result, found := value, false
	for _, sensitive := range sensitiveValues {
		if sensitive != "" && strings.Contains(result, sensitive) {
			result = strings.ReplaceAll(result, sensitive, "[REDACTED CREDENTIAL]")
			found = true
		}
	}
	return result, found
}

func decodedNumber(value any) (string, bool) {
	switch number := value.(type) {
	case json.Number:
		return number.String(), true
	case float64:
		return strconv.FormatFloat(number, 'f', -1, 64), true
	case float32:
		return strconv.FormatFloat(float64(number), 'f', -1, 32), true
	case int:
		return strconv.FormatInt(int64(number), 10), true
	case int64:
		return strconv.FormatInt(number, 10), true
	case int32:
		return strconv.FormatInt(int64(number), 10), true
	case uint:
		return strconv.FormatUint(uint64(number), 10), true
	case uint64:
		return strconv.FormatUint(number, 10), true
	case uint32:
		return strconv.FormatUint(uint64(number), 10), true
	default:
		return "", false
	}
}

func numericCredentialMatch(number, sensitive string) bool {
	if number == sensitive {
		return true
	}
	if len(sensitive) != 6 {
		return false
	}
	for _, char := range sensitive {
		if char < '0' || char > '9' {
			return false
		}
	}
	want, err := strconv.ParseUint(sensitive, 10, 64)
	if err != nil {
		return false
	}
	got, err := strconv.ParseUint(number, 10, 64)
	return err == nil && got == want
}

func SensitiveToolValues(call inference.ToolCall, tool *inference.Tool) []string {
	if tool == nil {
		return nil
	}
	properties, _ := tool.InputSchema["properties"].(map[string]any)
	var values []string
	for key, value := range call.Arguments {
		property, _ := properties[key].(map[string]any)
		sensitive, _ := property["x-sensitive"].(bool)
		text, ok := value.(string)
		if sensitive && ok && text != "" {
			values = append(values, text)
		}
	}
	return values
}

// RedactSensitiveToolCall removes Core-declared secret arguments before a
// tool exchange can enter model context, Session history, Memory, or logs.
func RedactSensitiveToolCall(call inference.ToolCall, tool *inference.Tool) inference.ToolCall {
	if tool == nil || call.Arguments == nil {
		return call
	}
	properties, _ := tool.InputSchema["properties"].(map[string]any)
	copyArgs := make(map[string]any, len(call.Arguments))
	for key, value := range call.Arguments {
		copyArgs[key] = value
		if property, ok := properties[key].(map[string]any); ok {
			if sensitive, _ := property["x-sensitive"].(bool); sensitive {
				copyArgs[key] = "[REDACTED]"
			}
		}
	}
	call.Arguments = copyArgs
	return call
}

// FormatToolExchange is the canonical model-visible representation of one
// correlated call/result pair.
func FormatToolExchange(exchange ToolExchange) (string, error) {
	encodedCall, err := json.Marshal(exchange.Call)
	if err != nil {
		return "", err
	}
	content := "Tool call:\n" + string(encodedCall) + "\n" + inference.FormatToolResultForPrompt(exchange.Result)
	if exchange.Result.Error != nil && exchange.Result.Error.PermissionRequestID != "" {
		correlation, correlationErr := json.Marshal(struct {
			OriginalToolCallID  string `json:"original_tool_call_id"`
			PermissionRequestID string `json:"permission_request_id"`
		}{OriginalToolCallID: exchange.Call.ID, PermissionRequestID: exchange.Result.Error.PermissionRequestID})
		if correlationErr != nil {
			return "", correlationErr
		}
		content += "Structured approval correlation:\n" + string(correlation) + "\n"
	}
	return content, nil
}

// BindToolContext attaches tools and correlated exchanges to their existing
// budgeted messages. It never adds another model-visible copy.
func BindToolContext(messages []inference.Message, tools []inference.Tool, exchanges []ToolExchange, provenance string) error {
	for index := range messages {
		if messages[index].Role == "system" {
			messages[index].Tools = append([]inference.Tool(nil), tools...)
			break
		}
	}
	used := make([]bool, len(exchanges))
	for index := range messages {
		if messages[index].Provenance != provenance {
			continue
		}
		matched := false
		for exchangeIndex := range exchanges {
			if used[exchangeIndex] {
				continue
			}
			content, err := FormatToolExchange(exchanges[exchangeIndex])
			if err != nil {
				return err
			}
			if content != messages[index].Content {
				continue
			}
			messages[index].ToolCall = &exchanges[exchangeIndex].Call
			messages[index].ToolResult = &exchanges[exchangeIndex].Result
			used[exchangeIndex] = true
			matched = true
			break
		}
		if !matched {
			return fmt.Errorf("cognitive execution: tool exchange metadata missing")
		}
	}
	return nil
}
