package dollmind

import (
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"

	cognitiveexecution "github.com/Neon-Dolls/neondoll/Core/CognitiveExecution"
	inference "github.com/Neon-Dolls/neondoll/Core/Inference"
	pulse "github.com/Neon-Dolls/neondoll/Core/Pulse"
	skill "github.com/Neon-Dolls/neondoll/Core/Skill"
)

func skillSelectionTool() inference.Tool {
	return inference.Tool{Name: skillCapability + inference.ToolNameDelimiter + skillOperationRecordSelection,
		Description: "Retain a bounded explicit Skill selection record for later Reflection, or attach a later observable outcome using its stable selection_reference. Never include hidden reasoning.", CapabilityID: skillCapability, OperationID: skillOperationRecordSelection,
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{
			"selection_reference": map[string]any{"type": "string", "description": "Stable reference returned by an earlier selection record; when set, outcome is required and the original selection fields are preserved"},
			"task_reference":      map[string]any{"type": "string"}, "surface": map[string]any{"type": "string", "enum": []string{"interaction", "orient", "plan", "reflection"}},
			"selected_id": map[string]any{"type": "string"}, "selected_revision": map[string]any{"type": "integer", "minimum": 1},
			"alternatives": map[string]any{"type": "array", "items": map[string]any{"type": "object", "properties": map[string]any{"id": map[string]any{"type": "string"}, "revision": map[string]any{"type": "integer", "minimum": 1}}, "required": []string{"id", "revision"}}},
			"summary":      map[string]any{"type": "string", "description": "Brief explicit decision summary, not hidden reasoning"}, "outcome": map[string]any{"type": "string", "description": "Observable outcome when known"},
		}, "anyOf": []any{
			map[string]any{"required": []string{"task_reference", "surface", "summary"}},
			map[string]any{"required": []string{"selection_reference", "outcome"}},
		}}}
}

func (executor *ToolExecutor) recordSkillSelection(correlation cognitiveexecution.ToolCorrelation, call inference.ToolCall) inference.ToolResult {
	if executor.reflectionRecorder == nil {
		return failureResult(call.ID, "selection_record_unavailable", "bounded reflective evidence storage is unavailable")
	}
	if reference := stringValue(call.Arguments["selection_reference"]); reference != "" {
		return executor.recordSkillSelectionOutcome(correlation, call, reference)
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
	identity := correlation.CognitiveRunID
	if identity == "" {
		identity = string(correlation.TurnID)
	}
	reference := "skill-selection:" + uuid.NewString()
	if identity != "" && call.ID != "" {
		reference = "skill-selection:" + identity + ":" + call.ID
	}
	evidence := pulse.ReflectiveEvidence{ID: reference, Kind: "skill_selection", Summary: string(encoded), OccurredAt: correlation.OperationStartedAt, Weight: .12}
	if evidence.OccurredAt.IsZero() {
		evidence.OccurredAt = time.Now().UTC()
	}
	if err := executor.reflectionRecorder.RecordReflectiveEvidence(evidence); err != nil {
		return failureResult(call.ID, "selection_record_failed", err.Error())
	}
	return inference.ToolResult{ToolCallID: call.ID, Status: inference.ToolResultSuccess, Result: map[string]any{"record": record, "selection_reference": reference, "retained_for_reflection": true}}
}

func (executor *ToolExecutor) recordSkillSelectionOutcome(correlation cognitiveexecution.ToolCorrelation, call inference.ToolCall, reference string) inference.ToolResult {
	outcome := stringValue(call.Arguments["outcome"])
	if outcome == "" {
		return failureResult(call.ID, "invalid_arguments", "outcome is required with selection_reference")
	}
	store, ok := executor.reflectionRecorder.(interface {
		ReflectiveEvidence() []pulse.ReflectiveEvidence
		UpdateReflectiveEvidence(uint64, pulse.ReflectiveEvidence) error
	})
	if !ok {
		return failureResult(call.ID, "selection_outcome_unavailable", "reflective evidence updates are unavailable")
	}
	var evidence *pulse.ReflectiveEvidence
	for _, candidate := range store.ReflectiveEvidence() {
		if candidate.ID == reference && candidate.Kind == "skill_selection" {
			copy := candidate
			evidence = &copy
			break
		}
	}
	if evidence == nil {
		return failureResult(call.ID, "selection_reference_not_found", "selection reference is unknown, displaced, or already settled")
	}
	var record skill.SelectionRecord
	if err := json.Unmarshal([]byte(evidence.Summary), &record); err != nil || record.Validate() != nil {
		return failureResult(call.ID, "selection_reference_invalid", "selection reference no longer contains a valid selection record")
	}
	if record.Outcome == outcome {
		return inference.ToolResult{ToolCallID: call.ID, Status: inference.ToolResultSuccess, Result: map[string]any{"record": record, "selection_reference": reference, "retained_for_reflection": true, "idempotent": true}}
	}
	record.Outcome = outcome
	encoded, _ := json.Marshal(record)
	if len(encoded) > pulse.MaxReflectiveEvidenceSummary {
		return failureResult(call.ID, "selection_record_too_large", "selection record exceeds the bounded reflective evidence limit")
	}
	updated := *evidence
	updated.Summary = string(encoded)
	updated.OccurredAt = correlation.OperationStartedAt
	if updated.OccurredAt.IsZero() {
		updated.OccurredAt = time.Now().UTC()
	}
	if err := store.UpdateReflectiveEvidence(evidence.Revision, updated); err != nil {
		code := "selection_outcome_failed"
		if errors.Is(err, pulse.ErrReflectiveEvidenceMissing) || errors.Is(err, pulse.ErrReflectiveEvidenceStale) {
			code = "selection_reference_unavailable"
		}
		return failureResult(call.ID, code, err.Error())
	}
	return inference.ToolResult{ToolCallID: call.ID, Status: inference.ToolResultSuccess, Result: map[string]any{"record": record, "selection_reference": reference, "retained_for_reflection": true}}
}

func stringValue(value any) string { result, _ := value.(string); return strings.TrimSpace(result) }
