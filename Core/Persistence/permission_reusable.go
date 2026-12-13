package persistence

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	peer "github.com/Neon-Dolls/neondoll/Core/Peer"
	permissionrequest "github.com/Neon-Dolls/neondoll/Core/PermissionRequest"
)

func (s *store) AppendPermissionReusableAuthority(ctx context.Context, dollID, requestID string, expiresAt *time.Time, expectedPrimaryEventID string, actor peer.InteractionAttributionSnapshot, observed time.Time) (peer.AuthorityDecision, error) {
	w, err := s.beginImmediatePeerWrite(ctx)
	if err != nil {
		return peer.AuthorityDecision{}, err
	}
	defer w.rollback(context.Background())
	request, err := scanPermissionRequest(w.conn.QueryRowContext(ctx, `SELECT `+permissionRequestColumns+` FROM permission_requests WHERE request_id=?`, requestID))
	if err != nil {
		return peer.AuthorityDecision{}, err
	}
	decisionID := peer.PermissionReusableDecisionID(requestID)
	if request.Status == permissionrequest.StatusApproved && request.ApprovalUse == peer.GrantReusable {
		var data []byte
		if err = w.conn.QueryRowContext(ctx, `SELECT decision_json FROM peer_authority_decisions WHERE doll_id=? AND decision_id=?`, dollID, decisionID).Scan(&data); err != nil {
			return peer.AuthorityDecision{}, err
		}
		var existing peer.AuthorityDecision
		if json.Unmarshal(data, &existing) != nil || existing.Validate() != nil {
			return peer.AuthorityDecision{}, peer.ErrInvalidDecision
		}
		return existing, nil
	}
	if request.Status != permissionrequest.StatusPending || request.DollID != dollID || request.RecipientPeerID != string(actor.PeerID) || request.Capability == "" || request.Operation == "" {
		return peer.AuthorityDecision{}, permissionrequest.ErrInvalidTransition
	}
	var stateJSON []byte
	if err = w.conn.QueryRowContext(ctx, `SELECT state_json FROM peer_primary_state WHERE doll_id=? AND last_event_id=?`, dollID, expectedPrimaryEventID).Scan(&stateJSON); err != nil {
		if err == sql.ErrNoRows {
			return peer.AuthorityDecision{}, peer.ErrStalePrimary
		}
		return peer.AuthorityDecision{}, err
	}
	var state peer.PrimaryState
	if json.Unmarshal(stateJSON, &state) != nil || state.PeerID != actor.PeerID {
		return peer.AuthorityDecision{}, peer.ErrInsufficientAssurance
	}
	if err = validateAuthorityActorConn(ctx, w.conn, dollID, actor, observed); err != nil {
		return peer.AuthorityDecision{}, err
	}
	var arguments map[string]any
	if len(request.Arguments) == 0 || json.Unmarshal(request.Arguments, &arguments) != nil {
		return peer.AuthorityDecision{}, permissionrequest.ErrInvalidRequest
	}
	scope, err := peer.CanonicalActionScope(request.Capability, request.Operation, arguments)
	if err != nil {
		return peer.AuthorityDecision{}, err
	}
	if err = peer.ValidateNonReservedAuthorityTarget(scope); err != nil {
		return peer.AuthorityDecision{}, err
	}
	effective, latest, hasLatest, err := authorityTimeFloor(ctx, w.conn, dollID, observed)
	if err != nil {
		return peer.AuthorityDecision{}, err
	}
	if !request.ExpiresAt.After(effective) {
		return peer.AuthorityDecision{}, permissionrequest.ErrExpired
	}
	if expiresAt != nil && !expiresAt.After(effective) {
		return peer.AuthorityDecision{}, fmt.Errorf("%w: expiry must be after live authority time floor %s", peer.ErrInvalidDecision, effective.Format(time.RFC3339Nano))
	}
	var sequence int
	if err = w.conn.QueryRowContext(ctx, `SELECT COALESCE(MAX(sequence),0)+1 FROM peer_authority_decisions WHERE doll_id=?`, dollID).Scan(&sequence); err != nil {
		return peer.AuthorityDecision{}, err
	}
	issuedAt := effective
	if hasLatest && issuedAt.Before(latest.IssuedAt) {
		issuedAt = latest.IssuedAt
	}
	decision := peer.AuthorityDecision{SchemaVersion: peer.SchemaVersion, DecisionID: decisionID, IssuerPeerID: actor.PeerID, IssuerRoleAtIssue: peer.IssuerPrimaryPeer,
		Subject: peer.AuthoritySubject{DollID: dollID}, Action: scope, Effect: peer.EffectAllow, Use: peer.GrantReusable,
		IssuedAt: issuedAt, ExpiresAt: expiresAt, TieBreaker: fmt.Sprintf("%020d", sequence), Assurance: peer.AssuranceAccount,
		Provenance: "authenticated-permission-reusable:" + requestID + ":binding:" + actor.BindingID}
	if err = decision.Validate(); err != nil {
		return peer.AuthorityDecision{}, err
	}
	data, _ := json.Marshal(decision)
	if _, err = w.conn.ExecContext(ctx, `INSERT INTO peer_authority_decisions(doll_id,sequence,decision_id,issued_at,tie_breaker,decision_json) VALUES(?,?,?,?,?,?)`, dollID, sequence, decision.DecisionID, decision.IssuedAt.Format(time.RFC3339Nano), decision.TieBreaker, data); err != nil {
		return peer.AuthorityDecision{}, err
	}
	result, err := w.conn.ExecContext(ctx, `UPDATE permission_requests SET status=?,resolved_at=?,resolving_authority=?,approval_use=?,continuation_status=?,continuation_updated_at=? WHERE request_id=? AND status=?`,
		permissionrequest.StatusApproved, formatTime(effective), actor.PeerID, peer.GrantReusable, permissionrequest.ContinuationReady, formatTime(effective), requestID, permissionrequest.StatusPending)
	if err != nil {
		return peer.AuthorityDecision{}, err
	}
	if changed, _ := result.RowsAffected(); changed != 1 {
		return peer.AuthorityDecision{}, permissionrequest.ErrInvalidTransition
	}
	if err = w.commit(ctx); err != nil {
		return peer.AuthorityDecision{}, err
	}
	return decision, nil
}
