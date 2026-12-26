package dollmind

import (
	"context"
	"errors"
	"time"

	"github.com/Neon-Dolls/neondoll/Core/CognitiveExecution"
	"github.com/Neon-Dolls/neondoll/Core/Inference"
	"github.com/Neon-Dolls/neondoll/Core/Peer"
)

const peerCapability = "core.peers"
const (
	peerOperationList                  = "list"
	peerOperationRead                  = "read"
	peerOperationRecognize             = "recognize"
	peerOperationRevise                = "revise_relationship"
	peerOperationEnd                   = "end_relationship"
	peerOperationPrimary               = "primary"
	peerOperationRequestPrimaryRelease = "request_primary_release"
	peerOperationEnrollCredential      = "enroll_credential"
	peerOperationRevokeCredential      = "revoke_credential"
	peerOperationPrimaryDecision       = "primary_decision"
	peerOperationAffirmPrimary         = "affirm_primary"
	peerOperationAuthorityDecision     = "authority_decision"
	peerOperationDelegateAuthority     = "delegate_authority"
	peerOperationRevokeDelegation      = "revoke_delegation"
	peerOperationPendingAuthority      = "pending_imported_authority"
	peerOperationResolveAuthority      = "resolve_imported_authority"
)

func peerTool(operation, description string, properties map[string]any, required ...string) inference.Tool {
	schema := map[string]any{"type": "object", "properties": properties}
	if len(required) > 0 {
		schema["required"] = required
	}
	return inference.Tool{Name: peerCapability + inference.ToolNameDelimiter + operation, Description: description, CapabilityID: peerCapability, OperationID: operation, InputSchema: schema}
}
func peerPrimaryTool() inference.Tool {
	return peerTool(peerOperationPrimary, "Read the current canonical Primary Peer allegiance and outstanding release request.", map[string]any{})
}
func peerRequestPrimaryReleaseTool() inference.Tool {
	return peerTool(peerOperationRequestPrimaryRelease, "Autonomously request release from the current Primary allegiance. This commits the request but does not grant release.", map[string]any{"expected_event_id": map[string]any{"type": "string"}, "reason": map[string]any{"type": "string"}}, "expected_event_id", "reason")
}
func peerEnrollCredentialTool() inference.Tool {
	return peerTool(peerOperationEnrollCredential, "Enroll a passphrase or RFC 6238 TOTP secret for the exact authenticated Peer. First enrollment is explicit; later additions or replacements require existing_credential proof. replace_credential_id atomically retires one old method. Secrets are redacted.", map[string]any{"method": map[string]any{"type": "string", "enum": []string{"passphrase", "totp"}}, "credential": map[string]any{"type": "string", "x-sensitive": true}, "existing_credential": map[string]any{"type": "string", "x-sensitive": true}, "replace_credential_id": map[string]any{"type": "string"}}, "method", "credential")
}
func peerRevokeCredentialTool() inference.Tool {
	return peerTool(peerOperationRevokeCredential, "Revoke one credential for the exact authenticated Peer after verifying an enrolled credential. The last active credential cannot be revoked. Proof is redacted and never echoed.", map[string]any{"credential_id": map[string]any{"type": "string"}, "credential": map[string]any{"type": "string", "x-sensitive": true}}, "credential_id", "credential")
}
func peerPrimaryDecisionTool() inference.Tool {
	return peerTool(peerOperationPrimaryDecision, "Submit one explicit Primary decision from this exact authenticated conversation using either an enrolled passphrase or TOTP. Core validates actor, acting binding, operation, target, current allegiance event and release request, then commits atomically. The credential is never echoed.", map[string]any{"operation": map[string]any{"type": "string", "enum": []string{"establish", "release", "transfer"}}, "expected_event_id": map[string]any{"type": "string"}, "target_peer_id": map[string]any{"type": "string"}, "credential": map[string]any{"type": "string", "x-sensitive": true}}, "operation", "expected_event_id", "credential")
}
func peerAffirmPrimaryTool() inference.Tool {
	return peerTool(peerOperationAffirmPrimary, "Affirm current Primary allegiance using the exact authenticated account binding; no stronger credential is required.", map[string]any{"expected_event_id": map[string]any{"type": "string"}}, "expected_event_id")
}
func peerAuthorityDecisionTool() inference.Tool {
	return peerTool(peerOperationAuthorityDecision, "Issue an append-only reusable allowance or prohibition for one exact subject and action, or revoke your own prior decision. Core derives the exact authenticated issuer and role. An ordinary Peer is limited to an active exact-scope delegation; Primary decisions retain precedence.", map[string]any{
		"effect":     map[string]any{"type": "string", "enum": []string{"allow", "prohibit", "revoke"}},
		"capability": map[string]any{"type": "string"}, "operation": map[string]any{"type": "string"}, "resource": map[string]any{"type": "string"},
		"expires_at":          map[string]any{"type": "string", "description": "Optional absolute RFC3339 expiry."},
		"revokes_decision_id": map[string]any{"type": "string"},
	}, "effect")
}
func peerDelegateAuthorityTool() inference.Tool {
	return peerTool(peerOperationDelegateAuthority, "As the exact authenticated current Primary Peer, grant an exact-scope delegation to a recognized Peer after fresh passphrase or TOTP re-verification. The credential is never echoed.", map[string]any{
		"grantee_peer_id": map[string]any{"type": "string"},
		"capability":      map[string]any{"type": "string"}, "operation": map[string]any{"type": "string"}, "resource": map[string]any{"type": "string"},
		"expires_at": map[string]any{"type": "string", "description": "Optional absolute RFC3339 expiry."},
		"credential": map[string]any{"type": "string", "x-sensitive": true},
	}, "grantee_peer_id", "capability", "operation", "credential")
}
func peerRevokeDelegationTool() inference.Tool {
	return peerTool(peerOperationRevokeDelegation, "As the exact authenticated current Primary Peer, revoke one delegation after fresh passphrase or TOTP re-verification. Scope and grantee are derived from the stored grant; the credential is never echoed.", map[string]any{
		"delegation_id": map[string]any{"type": "string"}, "credential": map[string]any{"type": "string", "x-sensitive": true},
	}, "delegation_id", "credential")
}
func peerPendingAuthorityTool() inference.Tool {
	return peerTool(peerOperationPendingAuthority, "Inspect authority assertions imported in quarantine. These records are historical evidence and are not active grants.", map[string]any{})
}
func peerResolveAuthorityTool() inference.Tool {
	return peerTool(peerOperationResolveAuthority, "As the exact authenticated current Primary, explicitly dismiss one quarantined authority record or link it to a separately issued destination decision for the exact same scope. Imported grants are never activated in place.", map[string]any{
		"record_id": map[string]any{"type": "string"}, "resolution": map[string]any{"type": "string", "enum": []string{"dismiss", "supersede"}}, "resolution_decision_id": map[string]any{"type": "string"},
	}, "record_id", "resolution")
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
	case peerOperationPrimary:
		state, err := e.peers.Primary(ctx)
		if err != nil {
			return peerFailure(call.ID, err)
		}
		return inference.ToolResult{ToolCallID: call.ID, Status: inference.ToolResultSuccess, Result: map[string]any{"peer_id": state.PeerID, "release_requested": state.ReleaseRequested, "release_request_event_id": state.ReleaseRequestEventID, "last_event_id": state.LastEventID, "revision": state.Revision}}
	case peerOperationRequestPrimaryRelease:
		state, err := e.peers.RequestPrimaryRelease(ctx, stringValue(call.Arguments["expected_event_id"]), peerCognitiveProvenance(correlation, call.ID)+":"+stringValue(call.Arguments["reason"]))
		if err != nil {
			return peerFailure(call.ID, err)
		}
		return inference.ToolResult{ToolCallID: call.ID, Status: inference.ToolResultSuccess, Result: map[string]any{"outcome": "release_requested", "last_event_id": state.LastEventID, "peer_id": state.PeerID}}
	case peerOperationEnrollCredential:
		attribution, ok := peer.InteractionAttributionFromContext(ctx)
		if !ok || attribution.Snapshot().PeerID == "" {
			return failureResult(call.ID, "authentication_required", "exact authenticated Peer attribution is required")
		}
		snapshot := attribution.Snapshot()
		resolution, err := e.peers.ResolveEvidenceID(ctx, snapshot.EvidenceID)
		if err != nil || resolution.Status != peer.ResolutionVerified || resolution.PeerID != snapshot.PeerID || resolution.Binding == nil || resolution.Binding.BindingID != snapshot.BindingID {
			return failureResult(call.ID, "authentication_required", "acting binding is not valid")
		}
		enrolled, err := e.peers.EnrollCredentialAuthenticated(ctx, peer.CredentialMethod(stringValue(call.Arguments["method"])), stringValue(call.Arguments["credential"]), stringValue(call.Arguments["existing_credential"]), stringValue(call.Arguments["replace_credential_id"]))
		if err != nil {
			return peerFailure(call.ID, err)
		}
		return inference.ToolResult{ToolCallID: call.ID, Status: inference.ToolResultSuccess, Result: map[string]any{"credential_id": enrolled.CredentialID, "method": enrolled.Method, "enrolled": true}}
	case peerOperationRevokeCredential:
		err := e.peers.RevokeCredentialAuthenticated(ctx, stringValue(call.Arguments["credential_id"]), stringValue(call.Arguments["credential"]))
		if err != nil {
			return peerFailure(call.ID, err)
		}
		return inference.ToolResult{ToolCallID: call.ID, Status: inference.ToolResultSuccess, Result: map[string]any{"credential_id": stringValue(call.Arguments["credential_id"]), "revoked": true}}
	case peerOperationPrimaryDecision:
		op := map[string]peer.ProtectedOperation{"establish": peer.OperationPrimaryEstablish, "release": peer.OperationPrimaryRelease, "transfer": peer.OperationPrimaryTransfer}[stringValue(call.Arguments["operation"])]
		state, err := e.peers.ExecutePrimaryDecisionAuthenticated(ctx, op, peer.ID(stringValue(call.Arguments["target_peer_id"])), stringValue(call.Arguments["expected_event_id"]), stringValue(call.Arguments["credential"]))
		if err != nil {
			return peerFailure(call.ID, err)
		}
		return inference.ToolResult{ToolCallID: call.ID, Status: inference.ToolResultSuccess, Result: map[string]any{"committed": true, "peer_id": state.PeerID, "last_event_id": state.LastEventID, "release_requested": state.ReleaseRequested}}
	case peerOperationAffirmPrimary:
		state, err := e.peers.AffirmPrimaryAuthenticated(ctx, stringValue(call.Arguments["expected_event_id"]))
		if err != nil {
			return peerFailure(call.ID, err)
		}
		return inference.ToolResult{ToolCallID: call.ID, Status: inference.ToolResultSuccess, Result: map[string]any{"affirmed": true, "last_event_id": state.LastEventID}}
	case peerOperationAuthorityDecision:
		effect := peer.AuthorityEffect(stringValue(call.Arguments["effect"]))
		var expiry *time.Time
		if raw := stringValue(call.Arguments["expires_at"]); raw != "" {
			parsed, parseErr := time.Parse(time.RFC3339, raw)
			if parseErr != nil {
				return failureResult(call.ID, "invalid_arguments", "expires_at must be an RFC3339 timestamp")
			}
			expiry = &parsed
		}
		decision, err := e.peers.IssueAuthorityAuthenticated(ctx, peer.PrimaryAuthorityRequest{Effect: effect, Action: peer.ActionScope{Capability: stringValue(call.Arguments["capability"]), Operation: stringValue(call.Arguments["operation"]), Resource: stringValue(call.Arguments["resource"])}, ExpiresAt: expiry, RevokesDecisionID: stringValue(call.Arguments["revokes_decision_id"])})
		if err != nil {
			return peerFailure(call.ID, err)
		}
		return inference.ToolResult{ToolCallID: call.ID, Status: inference.ToolResultSuccess, Result: map[string]any{"decision_id": decision.DecisionID, "effect": decision.Effect, "action": decision.Action, "issued_at": decision.IssuedAt, "expires_at": decision.ExpiresAt, "reusable": decision.Use == peer.GrantReusable}}
	case peerOperationDelegateAuthority:
		var expiry *time.Time
		if raw := stringValue(call.Arguments["expires_at"]); raw != "" {
			parsed, parseErr := time.Parse(time.RFC3339, raw)
			if parseErr != nil {
				return failureResult(call.ID, "invalid_arguments", "expires_at must be an RFC3339 timestamp")
			}
			expiry = &parsed
		}
		event, err := e.peers.GrantDelegationAuthenticated(ctx, peer.DelegationRequest{GranteePeerID: peer.ID(stringValue(call.Arguments["grantee_peer_id"])), Action: peer.ActionScope{Capability: stringValue(call.Arguments["capability"]), Operation: stringValue(call.Arguments["operation"]), Resource: stringValue(call.Arguments["resource"])}, ExpiresAt: expiry}, stringValue(call.Arguments["credential"]))
		if err != nil {
			return peerFailure(call.ID, err)
		}
		return inference.ToolResult{ToolCallID: call.ID, Status: inference.ToolResultSuccess, Result: map[string]any{"delegation_id": event.DelegationID, "grantee_peer_id": event.GranteePeerID, "subject": event.Subject, "action": event.Action, "issued_at": event.At, "expires_at": event.ExpiresAt}}
	case peerOperationRevokeDelegation:
		event, err := e.peers.RevokeDelegationAuthenticated(ctx, stringValue(call.Arguments["delegation_id"]), stringValue(call.Arguments["credential"]))
		if err != nil {
			return peerFailure(call.ID, err)
		}
		return inference.ToolResult{ToolCallID: call.ID, Status: inference.ToolResultSuccess, Result: map[string]any{"delegation_id": event.DelegationID, "revoked": true, "revoked_at": event.At}}
	case peerOperationPendingAuthority:
		records, err := e.peers.PendingImportedAuthority(ctx)
		if err != nil {
			return peerFailure(call.ID, err)
		}
		return inference.ToolResult{ToolCallID: call.ID, Status: inference.ToolResultSuccess, Result: map[string]any{"records": records}}
	case peerOperationResolveAuthority:
		err := e.peers.ResolveImportedAuthorityAuthenticated(ctx, stringValue(call.Arguments["record_id"]), stringValue(call.Arguments["resolution"]), stringValue(call.Arguments["resolution_decision_id"]))
		if err != nil {
			return peerFailure(call.ID, err)
		}
		return inference.ToolResult{ToolCallID: call.ID, Status: inference.ToolResultSuccess, Result: map[string]any{"record_id": stringValue(call.Arguments["record_id"]), "resolution": stringValue(call.Arguments["resolution"]), "resolved": true}}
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
