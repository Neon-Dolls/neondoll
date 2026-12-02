package dollmind

import (
	"encoding/json"
	"strings"
	"time"

	cognitiveexecution "github.com/Neon-Dolls/neondoll/Core/CognitiveExecution"
	inference "github.com/Neon-Dolls/neondoll/Core/Inference"
	pulse "github.com/Neon-Dolls/neondoll/Core/Pulse"
	skill "github.com/Neon-Dolls/neondoll/Core/Skill"
)

func skillSelectionTool() inference.Tool {
	return inference.Tool{Name: skillCapability + inference.ToolNameDelimiter + skillOperationRecordSelection,
		Description: "Retain a bounded explicit Skill selection/outcome record for later Reflection. Use after choosing among viable Skills and again when the observable outcome is known; never include hidden reasoning.", CapabilityID: skillCapability, OperationID: skillOperationRecordSelection,
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{
			"task_reference": map[string]any{"type": "string"}, "surface": map[string]any{"type": "string", "enum": []string{"interaction", "orient", "plan", "reflection"}},
			"selected_id": map[string]any{"type": "string"}, "selected_revision": map[string]any{"type": "integer", "minimum": 1},
			"alternatives": map[string]any{"type": "array", "items": map[string]any{"type": "object", "properties": map[string]any{"id": map[string]any{"type": "string"}, "revision": map[string]any{"type": "integer", "minimum": 1}}, "required": []string{"id", "revision"}}},
			"summary":      map[string]any{"type": "string", "description": "Brief explicit decision summary, not hidden reasoning"}, "outcome": map[string]any{"type": "string", "description": "Observable outcome when known"},
		}, "required": []string{"task_reference", "surface", "summary"}}}
}

func (executor *ToolExecutor) recordSkillSelection(correlation cognitiveexecution.ToolCorrelation, call inference.ToolCall) inference.ToolResult {
	if executor.reflectionRecorder == nil {
		return failureResult(call.ID, "selection_record_unavailable", "bounded reflective evidence storage is unavailable")
	}
	record := skill.SelectionRecord{SchemaVersion: skill.SchemaVersion, TaskReference: stringValue(call.Arguments["task_reference"]), Surface: skill.Surface(stringValue(call.Arguments["surface"])), Summary: stringValue(call.Arguments["summary"]), Outcome: stringValue(call.Arguments["outcome"])}
	if id := stringValue(call.Arguments["selected_id"]); id != "" {
		revision, ok := numericArgument(call.Arguments["selected_revision"])
		if !ok || revision < 1 {
			return failureResult(call.ID, "invalid_arguments", "selected_revision is required with selected_id")
		}
		record.Selected = &skill.Reference{ID: skill.ID(id), Revision: uint64(revision)}
	}
	if raw, ok := call.Arguments["alternatives"].([]any); ok {
		for _, item := range raw {
			value, ok := item.(map[string]any)
			if !ok {
				return failureResult(call.ID, "invalid_arguments", "alternatives must contain objects")
			}
			revision, valid := numericArgument(value["revision"])
			id := stringValue(value["id"])
			if !valid || revision < 1 || id == "" {
				return failureResult(call.ID, "invalid_arguments", "alternative id and revision are required")
			}
			record.Alternatives = append(record.Alternatives, skill.Reference{ID: skill.ID(id), Revision: uint64(revision)})
		}
	}
	if err := record.Validate(); err != nil {
		return skillFailure(call.ID, "invalid_selection_record", err)
	}
	encoded, _ := json.Marshal(record)
	if len(encoded) > pulse.MaxReflectiveEvidenceSummary {
		return failureResult(call.ID, "selection_record_too_large", "selection record exceeds the bounded reflective evidence limit")
	}
	id := correlation.CognitiveRunID
	if id == "" {
		id = string(correlation.TurnID)
	}
	if id == "" {
		id = record.TaskReference
	}
	evidence := pulse.ReflectiveEvidence{ID: "skill-selection:" + id + ":" + call.ID, Kind: "skill_selection", Summary: string(encoded), OccurredAt: correlation.OperationStartedAt, Weight: .12}
	if evidence.OccurredAt.IsZero() {
		evidence.OccurredAt = time.Now().UTC()
	}
	if err := executor.reflectionRecorder.RecordReflectiveEvidence(evidence); err != nil {
		return failureResult(call.ID, "selection_record_failed", err.Error())
	}
	return inference.ToolResult{ToolCallID: call.ID, Status: inference.ToolResultSuccess, Result: map[string]any{"record": record, "retained_for_reflection": true}}
}

func stringValue(value any) string { result, _ := value.(string); return strings.TrimSpace(result) }
