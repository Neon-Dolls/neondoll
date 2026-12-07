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
	return peerTool(peerOperationList, "List a bounded page of your active recognized Peer relationships. Identity is not authority; use read for selected relationship prose.", map[string]any{"offset": map[string]any{"type": "integer"}, "limit": map[string]any{"type": "integer"}})
}
func peerReadTool() inference.Tool {
	return peerTool(peerOperationRead, "Read your current Doll-authored relationship understanding for one stable Peer identity.", map[string]any{"peer_id": map[string]any{"type": "string"}}, "peer_id")
}
func peerRecognizeTool() inference.Tool {
	return peerTool(peerOperationRecognize, "Recognize an authenticated unknown participant using only the trusted evidence_id supplied by Core. Core allocates identity; recognition grants no authority or Primary allegiance. An initial relationship description is optional.", map[string]any{"evidence_id": map[string]any{"type": "string"}, "display_name": map[string]any{"type": "string"}, "description": map[string]any{"type": "string"}}, "evidence_id")
}
func peerReviseTool() inference.Tool {
	return peerTool(peerOperationRevise, "Replace your complete current relationship description for a recognized Peer. This is your understanding, not a permission record. Supply the current revision (0 when no description exists).", map[string]any{"peer_id": map[string]any{"type": "string"}, "expected_revision": map[string]any{"type": "integer"}, "content": map[string]any{"type": "string"}}, "peer_id", "expected_revision", "content")
}
func peerEndTool() inference.Tool {
	return peerTool(peerOperationEnd, "End an ordinary relationship while preserving canonical identity, bindings, memories, and authority records. This cannot dissolve Primary allegiance.", map[string]any{"peer_id": map[string]any{"type": "string"}, "expected_revision": map[string]any{"type": "integer"}}, "peer_id", "expected_revision")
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
		values, err := e.peers.Relationships(ctx, offset, limit)
		if err != nil {
			return peerFailure(call.ID, err)
		}
		items := make([]map[string]any, 0, len(values))
		for _, value := range values {
			_, description, readErr := e.peers.Relationship(ctx, value.PeerID)
			if readErr != nil {
				return peerFailure(call.ID, readErr)
			}
			item := map[string]any{"peer_id": value.PeerID, "recognized_at": value.RecognizedAt, "description_available": description != nil}
			if description != nil {
				item["revision"] = description.Revision
			}
			items = append(items, item)
		}
		return inference.ToolResult{ToolCallID: call.ID, Status: inference.ToolResultSuccess, Result: map[string]any{"peers": items, "offset": offset, "limit": limit, "bounded": true}}
	case peerOperationRead:
		id := peer.ID(stringValue(call.Arguments["peer_id"]))
		rel, desc, err := e.peers.Relationship(ctx, id)
		if err != nil {
			return peerFailure(call.ID, err)
		}
		result := map[string]any{"peer_id": id, "recognized_at": rel.RecognizedAt, "active": rel.Active(), "revision": uint64(0), "max_tokens": e.peers.MaxRelationshipTokens()}
		if desc != nil {
			result["content"] = desc.Content
			result["revision"] = desc.Revision
			result["updated_at"] = desc.UpdatedAt
			result["provenance"] = desc.Provenance
		}
		return inference.ToolResult{ToolCallID: call.ID, Status: inference.ToolResultSuccess, Result: result}
	case peerOperationRecognize:
		identity, rel, desc, err := e.peers.Recognize(ctx, peer.RecognitionRequest{EvidenceID: stringValue(call.Arguments["evidence_id"]), DisplayName: stringValue(call.Arguments["display_name"]), InitialDescription: stringValue(call.Arguments["description"]), Provenance: peerCognitiveProvenance(correlation, call.ID)})
		if err != nil {
			return peerFailure(call.ID, err)
		}
		result := map[string]any{"peer_id": identity.ID, "recognized_at": rel.RecognizedAt, "revision": uint64(0), "authority_granted": false, "primary_established": false}
		if desc != nil {
			result["revision"] = desc.Revision
			result["content"] = desc.Content
		}
		return inference.ToolResult{ToolCallID: call.ID, Status: inference.ToolResultSuccess, Result: result}
	case peerOperationRevise:
		revision, ok := uint64Value(call.Arguments["expected_revision"])
		if !ok {
			return failureResult(call.ID, "invalid_arguments", "expected_revision must be a non-negative integer")
		}
		next, err := e.peers.ReviseRelationship(ctx, peer.RelationshipRevisionRequest{PeerID: peer.ID(stringValue(call.Arguments["peer_id"])), ExpectedRevision: revision, Content: stringValue(call.Arguments["content"]), Provenance: peerCognitiveProvenance(correlation, call.ID)})
		if err != nil {
			return peerFailure(call.ID, err)
		}
		return inference.ToolResult{ToolCallID: call.ID, Status: inference.ToolResultSuccess, Result: map[string]any{"peer_id": next.PeerID, "revision": next.Revision, "outcome": "committed", "estimated_tokens": peer.EstimatedRelationshipTokens(next.Content), "max_tokens": e.peers.MaxRelationshipTokens(), "authority_changed": false}}
	case peerOperationEnd:
		revision, ok := uint64Value(call.Arguments["expected_revision"])
		if !ok {
			return failureResult(call.ID, "invalid_arguments", "expected_revision must be a non-negative integer")
		}
		err := e.peers.EndRelationship(ctx, peer.ID(stringValue(call.Arguments["peer_id"])), revision)
		if err != nil {
			return peerFailure(call.ID, err)
		}
		return inference.ToolResult{ToolCallID: call.ID, Status: inference.ToolResultSuccess, Result: map[string]any{"outcome": "ended", "identity_preserved": true, "bindings_preserved": true, "authority_changed": false}}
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
