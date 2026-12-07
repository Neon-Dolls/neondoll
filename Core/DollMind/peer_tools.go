package dollmind

import (
	"context"
	"errors"

	"github.com/Neon-Dolls/neondoll/Core/CognitiveExecution"
	"github.com/Neon-Dolls/neondoll/Core/Inference"
	"github.com/Neon-Dolls/neondoll/Core/Peer"
)

const peerCapability = "core.peers"
const (
	peerOperationList      = "list"
	peerOperationRead      = "read"
	peerOperationRecognize = "recognize"
	peerOperationRevise    = "revise_relationship"
	peerOperationEnd       = "end_relationship"
)

func peerTool(operation, description string, properties map[string]any, required ...string) inference.Tool {
	schema := map[string]any{"type": "object", "properties": properties}
	if len(required) > 0 {
		schema["required"] = required
	}
	return inference.Tool{Name: peerCapability + inference.ToolNameDelimiter + operation, Description: description, CapabilityID: peerCapability, OperationID: operation, InputSchema: schema}
}
func peerListTool() inference.Tool {
	return peerTool(peerOperationList, "List or filter a bounded page of recognized Peer relationships. Active relationships are the default; include_ended also discovers ended relationships. Display labels are unverified discovery aids, never identity or authority. Use read for selected prose.", map[string]any{"offset": map[string]any{"type": "integer"}, "limit": map[string]any{"type": "integer"}, "query": map[string]any{"type": "string"}, "include_ended": map[string]any{"type": "boolean"}})
}
func peerReadTool() inference.Tool {
	return peerTool(peerOperationRead, "Read your current Doll-authored relationship understanding for one stable Peer identity.", map[string]any{"peer_id": map[string]any{"type": "string"}}, "peer_id")
}
func peerRecognizeTool() inference.Tool {
	tool := peerTool(peerOperationRecognize, "Establish an ordinary relationship by supplying exactly one of: trusted evidence_id for an authenticated external participant, or peer_id for an existing canonical identity. Reestablishment requires expected_state_revision. Core allocates new identity; recognition grants no authority or Primary allegiance. Initial replacement prose is optional.", map[string]any{"evidence_id": map[string]any{"type": "string"}, "peer_id": map[string]any{"type": "string"}, "expected_state_revision": map[string]any{"type": "integer"}, "display_name": map[string]any{"type": "string"}, "description": map[string]any{"type": "string"}})
	tool.InputSchema["oneOf"] = []any{map[string]any{"required": []string{"evidence_id"}}, map[string]any{"required": []string{"peer_id", "expected_state_revision"}}}
	return tool
}
func peerReviseTool() inference.Tool {
	return peerTool(peerOperationRevise, "Replace your complete current relationship description. Supply the current relationship state_revision so ending or reestablishment makes stale work fail even when prose is unchanged.", map[string]any{"peer_id": map[string]any{"type": "string"}, "expected_state_revision": map[string]any{"type": "integer"}, "content": map[string]any{"type": "string"}}, "peer_id", "expected_state_revision", "content")
}
func peerEndTool() inference.Tool {
	return peerTool(peerOperationEnd, "End an ordinary relationship using its current state_revision while preserving canonical identity, bindings, memories, and authority records. This cannot dissolve Primary allegiance.", map[string]any{"peer_id": map[string]any{"type": "string"}, "expected_state_revision": map[string]any{"type": "integer"}}, "peer_id", "expected_state_revision")
}

func (e *ToolExecutor) executePeerTool(ctx context.Context, correlation cognitiveexecution.ToolCorrelation, call inference.ToolCall, operation string) inference.ToolResult {
	if e.peers == nil {
		return failureResult(call.ID, "peer_unavailable", "Peer relationship service is unavailable")
	}
	switch operation {
	case peerOperationList:
		offset, limit := intValue(call.Arguments["offset"]), intValue(call.Arguments["limit"])
		if limit == 0 {
			limit = 20
		}
		includeEnded, _ := call.Arguments["include_ended"].(bool)
		values, err := e.peers.Relationships(ctx, peer.RelationshipQuery{Offset: offset, Limit: limit, Text: stringValue(call.Arguments["query"]), IncludeEnded: includeEnded})
		if err != nil {
			return peerFailure(call.ID, err)
		}
		items := make([]map[string]any, 0, len(values))
		for _, value := range values {
			rel := value.Relationship
			item := map[string]any{"peer_id": rel.PeerID, "display_label": value.DisplayLabel, "display_label_is_verified_identity": false, "recognized_at": rel.RecognizedAt, "state": map[bool]string{true: "active", false: "ended"}[rel.Active()], "state_revision": rel.StateRevision, "description_available": value.DescriptionRevision > 0, "description_revision": value.DescriptionRevision}
			items = append(items, item)
		}
		return inference.ToolResult{ToolCallID: call.ID, Status: inference.ToolResultSuccess, Result: map[string]any{"peers": items, "offset": offset, "limit": limit, "bounded": true}}
	case peerOperationRead:
		id := peer.ID(stringValue(call.Arguments["peer_id"]))
		rel, desc, err := e.peers.Relationship(ctx, id)
		if err != nil {
			return peerFailure(call.ID, err)
		}
		result := map[string]any{"peer_id": id, "recognized_at": rel.RecognizedAt, "active": rel.Active(), "state_revision": rel.StateRevision, "description_revision": uint64(0), "max_tokens": e.peers.MaxRelationshipTokens()}
		if desc != nil {
			result["content"] = desc.Content
			result["description_revision"] = desc.Revision
			result["updated_at"] = desc.UpdatedAt
			result["provenance"] = desc.Provenance
		}
		return inference.ToolResult{ToolCallID: call.ID, Status: inference.ToolResultSuccess, Result: result}
	case peerOperationRecognize:
		evidenceID, peerID := stringValue(call.Arguments["evidence_id"]), stringValue(call.Arguments["peer_id"])
		if (evidenceID == "") == (peerID == "") {
			return failureResult(call.ID, "invalid_arguments", "supply exactly one of evidence_id or peer_id")
		}
		var expected *uint64
		if value, exists := call.Arguments["expected_state_revision"]; exists {
			parsed, ok := uint64Value(value)
			if !ok {
				return failureResult(call.ID, "invalid_arguments", "expected_state_revision must be a non-negative integer")
			}
			expected = &parsed
		}
		if peerID != "" && expected == nil {
			return failureResult(call.ID, "invalid_arguments", "peer_id recognition requires expected_state_revision")
		}
		identity, rel, desc, err := e.peers.Recognize(ctx, peer.RecognitionRequest{EvidenceID: evidenceID, PeerID: peer.ID(peerID), ExpectedStateRevision: expected, DisplayName: stringValue(call.Arguments["display_name"]), InitialDescription: stringValue(call.Arguments["description"]), Provenance: peerCognitiveProvenance(correlation, call.ID)})
		if err != nil {
			return peerFailure(call.ID, err)
		}
		result := map[string]any{"peer_id": identity.ID, "recognized_at": rel.RecognizedAt, "state_revision": rel.StateRevision, "description_revision": uint64(0), "relationship_committed": true, "authority_granted": false, "primary_established": false}
		if desc != nil {
			result["description_revision"] = desc.Revision
			result["content"] = desc.Content
		}
		if evidenceID != "" {
			if attribution, ok := peer.InteractionAttributionFromContext(ctx); ok && attribution.Snapshot().EvidenceID == evidenceID {
				resolution, resolveErr := e.peers.ResolveEvidenceID(ctx, evidenceID)
				if resolveErr != nil || resolution.Status != peer.ResolutionVerified || resolution.PeerID != identity.ID || resolution.Binding == nil {
					return failureResultWithResult(call.ID, "participant_attribution_failed", "recognized identity could not be verified for the current participant", result)
				}
				if publishErr := attribution.PublishRecognized(ctx, evidenceID, identity.ID, resolution.Binding.BindingID); publishErr != nil {
					return failureResultWithResult(call.ID, "participant_registration_failed", publishErr.Error(), result)
				}
			}
		}
		return inference.ToolResult{ToolCallID: call.ID, Status: inference.ToolResultSuccess, Result: result}
	case peerOperationRevise:
		revision, ok := uint64Value(call.Arguments["expected_state_revision"])
		if !ok {
			return failureResult(call.ID, "invalid_arguments", "expected_state_revision must be a non-negative integer")
		}
		relationship, next, err := e.peers.ReviseRelationship(ctx, peer.RelationshipRevisionRequest{PeerID: peer.ID(stringValue(call.Arguments["peer_id"])), ExpectedStateRevision: revision, Content: stringValue(call.Arguments["content"]), Provenance: peerCognitiveProvenance(correlation, call.ID)})
		if err != nil {
			return peerFailure(call.ID, err)
		}
		return inference.ToolResult{ToolCallID: call.ID, Status: inference.ToolResultSuccess, Result: map[string]any{"peer_id": next.PeerID, "state_revision": relationship.StateRevision, "description_revision": next.Revision, "outcome": "committed", "estimated_tokens": peer.EstimatedRelationshipTokens(next.Content), "max_tokens": e.peers.MaxRelationshipTokens(), "authority_changed": false}}
	case peerOperationEnd:
		revision, ok := uint64Value(call.Arguments["expected_state_revision"])
		if !ok {
			return failureResult(call.ID, "invalid_arguments", "expected_state_revision must be a non-negative integer")
		}
		relationship, err := e.peers.EndRelationship(ctx, peer.ID(stringValue(call.Arguments["peer_id"])), revision)
		if err != nil {
			return peerFailure(call.ID, err)
		}
		return inference.ToolResult{ToolCallID: call.ID, Status: inference.ToolResultSuccess, Result: map[string]any{"outcome": "ended", "state_revision": relationship.StateRevision, "identity_preserved": true, "bindings_preserved": true, "authority_changed": false}}
	}
	return failureResult(call.ID, "unknown_operation", "unknown Peer operation")
}

func peerCognitiveProvenance(correlation cognitiveexecution.ToolCorrelation, callID string) string {
	run := correlation.CognitiveRunID
	if run == "" {
		run = string(correlation.TurnID)
	}
	if run == "" {
		run = "uncorrelated"
	}
	return "doll-cognition:" + run + ":tool:" + callID
}

func peerFailure(id string, err error) inference.ToolResult {
	code := "peer_operation_failed"
	switch {
	case errors.Is(err, peer.ErrRelationshipTooLarge):
		code = "relationship_too_large"
	case errors.Is(err, peer.ErrStaleRelationship):
		code = "stale_relationship"
	case errors.Is(err, peer.ErrInsufficientAssurance):
		code = "invalid_evidence"
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		code = "cancelled"
	}
	return failureResult(id, code, err.Error())
}

func failureResultWithResult(id, code, message string, result map[string]any) inference.ToolResult {
	failed := failureResult(id, code, message)
	failed.Result = result
	return failed
}

func intValue(value any) int { v, _ := uint64Value(value); return int(v) }
func uint64Value(value any) (uint64, bool) {
	switch v := value.(type) {
	case float64:
		if v >= 0 && v == float64(uint64(v)) {
			return uint64(v), true
		}
	case int:
		if v >= 0 {
			return uint64(v), true
		}
	case uint64:
		return v, true
	}
	return 0, false
}
