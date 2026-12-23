package persistence

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	peer "github.com/Neon-Dolls/neondoll/Core/Peer"
	"github.com/Neon-Dolls/neondoll/Core/PermissionRequest"
)

var _ permissionrequest.Store = (*store)(nil)

const permissionRequestColumns = `request_id, doll_id, recipient_peer_id, origin, action, question, capability, operation,
	arguments_json, status, created_at, expires_at, resolved_at, resolving_authority, approval_use, correlation_json,
	continuation_status, continuation_result_json, continuation_updated_at,
	notification_status, notification_lease_until, notification_delivered_at, notification_attempts, notification_error`

func (s *store) CreatePermissionRequest(ctx context.Context, value *permissionrequest.Request) error {
	correlation, err := json.Marshal(value.Correlation)
	if err != nil {
		return fmt.Errorf("encode permission request correlation: %w", err)
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO permission_requests (`+permissionRequestColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULL, ?, ?, ?, ?, ?, NULL, ?, NULL, NULL, 0, '')`, value.ID, value.DollID, value.RecipientPeerID,
		value.Origin, value.Action, value.Question, value.Capability, value.Operation, string(value.Arguments),
		value.Status, formatTime(value.CreatedAt), formatTime(value.ExpiresAt), value.ResolvingAuthority, value.ApprovalUse, string(correlation),
		value.ContinuationStatus, string(value.ContinuationResult), value.NotificationStatus)
	if err != nil {
		return fmt.Errorf("create permission request: %w", err)
	}
	return nil
}

func (s *store) LoadPermissionRequest(ctx context.Context, id permissionrequest.ID) (*permissionrequest.Request, error) {
	return scanPermissionRequest(s.db.QueryRowContext(ctx, `SELECT `+permissionRequestColumns+` FROM permission_requests WHERE request_id = ?`, id))
}

func (s *store) ListPendingPermissionRequests(ctx context.Context) ([]*permissionrequest.Request, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+permissionRequestColumns+` FROM permission_requests
		WHERE status = ? ORDER BY created_at, request_id`, permissionrequest.StatusPending)
	if err != nil {
		return nil, fmt.Errorf("list pending permission requests: %w", err)
	}
	defer rows.Close()
	var result []*permissionrequest.Request
	for rows.Next() {
		value, err := scanPermissionRequest(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, value)
	}
	return result, rows.Err()
}

func (s *store) HasUnresolvedPermissionForIntention(ctx context.Context, intentionID string, exclude permissionrequest.ID) (bool, error) {
	var exists int
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM permission_requests
		WHERE json_extract(correlation_json, '$.intention_id') = ? AND request_id <> ? AND (
			status = ? OR continuation_status IN (?, ?, ?, ?) OR
			notification_status IN (?, ?)))`, intentionID, exclude, permissionrequest.StatusPending,
		permissionrequest.ContinuationReady, permissionrequest.ContinuationClaimed, permissionrequest.ContinuationRunning, permissionrequest.ContinuationDenied,
		permissionrequest.NotificationPending, permissionrequest.NotificationDelivering).Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("query unresolved intention permission: %w", err)
	}
	return exists == 1, nil
}

func (s *store) TransitionPermissionRequest(ctx context.Context, id permissionrequest.ID, status permissionrequest.Status, at time.Time, authority string) (bool, error) {
	result, err := s.db.ExecContext(ctx, `UPDATE permission_requests
		SET status = ?, resolved_at = ?, resolving_authority = ?,
			approval_use = CASE WHEN ? = ? THEN ? ELSE approval_use END,
			continuation_status = CASE
				WHEN ? = ? AND continuation_status = ? THEN ?
				WHEN ? = ? AND continuation_status = ? THEN ?
				ELSE continuation_status END,
			continuation_updated_at = CASE WHEN continuation_status = ? THEN continuation_updated_at ELSE ? END
		WHERE request_id = ? AND status = ?`, status, formatTime(at), authority,
		status, permissionrequest.StatusApproved, peer.GrantOneTime,
		status, permissionrequest.StatusApproved, permissionrequest.ContinuationWaiting, permissionrequest.ContinuationReady,
		status, permissionrequest.StatusDenied, permissionrequest.ContinuationWaiting, permissionrequest.ContinuationDenied,
		permissionrequest.ContinuationNone, formatTime(at), id, permissionrequest.StatusPending)
	if err != nil {
		return false, fmt.Errorf("transition permission request: %w", err)
	}
	changed, err := result.RowsAffected()
	return changed == 1, err
}

func (s *store) ListReadyPermissionContinuations(ctx context.Context) ([]*permissionrequest.Request, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+permissionRequestColumns+` FROM permission_requests
		WHERE (status = ? AND continuation_status = ?) OR (status = ? AND continuation_status = ?)
		ORDER BY resolved_at, request_id`, permissionrequest.StatusApproved, permissionrequest.ContinuationReady,
		permissionrequest.StatusDenied, permissionrequest.ContinuationDenied)
	if err != nil {
		return nil, fmt.Errorf("list ready permission continuations: %w", err)
	}
	defer rows.Close()
	var result []*permissionrequest.Request
	for rows.Next() {
		value, scanErr := scanPermissionRequest(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		result = append(result, value)
	}
	return result, rows.Err()
}

func (s *store) ClaimPermissionContinuation(ctx context.Context, id permissionrequest.ID, at time.Time) (bool, error) {
	result, err := s.db.ExecContext(ctx, `UPDATE permission_requests SET continuation_status = CASE WHEN status = ? THEN ? ELSE ? END, continuation_updated_at = ?
		WHERE request_id = ? AND ((status = ? AND continuation_status = ?) OR (status = ? AND continuation_status = ?))`, permissionrequest.StatusApproved, permissionrequest.ContinuationClaimed, permissionrequest.ContinuationRunning,
		formatTime(at), id, permissionrequest.StatusApproved, permissionrequest.ContinuationReady,
		permissionrequest.StatusDenied, permissionrequest.ContinuationDenied)
	if err != nil {
		return false, fmt.Errorf("claim permission continuation: %w", err)
	}
	changed, err := result.RowsAffected()
	return changed == 1, err
}

func (s *store) ReleasePermissionContinuation(ctx context.Context, id permissionrequest.ID, at time.Time) (bool, error) {
	result, err := s.db.ExecContext(ctx, `UPDATE permission_requests SET continuation_status = ?, continuation_updated_at = ?
		WHERE request_id = ? AND status = ? AND continuation_status = ?`, permissionrequest.ContinuationReady,
		formatTime(at), id, permissionrequest.StatusApproved, permissionrequest.ContinuationClaimed)
	if err != nil {
		return false, fmt.Errorf("release permission continuation: %w", err)
	}
	changed, err := result.RowsAffected()
	return changed == 1, err
}

// CommitPermissionContinuationDispatch is the durable side-effect boundary.
// It binds the approved request's stored action and arguments to a one-time
// authority decision, spends it, and advances the continuation to Running in
// one SQLite transaction.
func (s *store) CommitPermissionContinuationDispatch(ctx context.Context, id permissionrequest.ID, observed time.Time) (*peer.ApprovalConsumption, error) {
	w, err := s.beginImmediatePeerWrite(ctx)
	if err != nil {
		return nil, err
	}
	defer w.rollback(context.Background())
	request, err := scanPermissionRequest(w.conn.QueryRowContext(ctx, `SELECT `+permissionRequestColumns+` FROM permission_requests WHERE request_id=?`, id))
	if err != nil {
		return nil, err
	}
	if request.Status != permissionrequest.StatusApproved || request.ApprovalUse != peer.GrantOneTime || request.ContinuationStatus != permissionrequest.ContinuationClaimed ||
		request.DollID == "" || request.RecipientPeerID == "" || request.ResolvingAuthority != request.RecipientPeerID {
		return nil, permissionrequest.ErrInvalidTransition
	}
	var arguments map[string]any
	if len(request.Arguments) == 0 || json.Unmarshal(request.Arguments, &arguments) != nil {
		return nil, permissionrequest.ErrInvalidRequest
	}
	scope, err := peer.CanonicalActionScope(request.Capability, request.Operation, arguments)
	if err != nil || peer.IsReservedAuthorityManagementScope(scope) {
		return nil, permissionrequest.ErrInvalidRequest
	}
	var stateJSON []byte
	if err = w.conn.QueryRowContext(ctx, `SELECT state_json FROM peer_primary_state WHERE doll_id=?`, request.DollID).Scan(&stateJSON); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, peer.ErrStalePrimary
		}
		return nil, fmt.Errorf("load current Primary for permission dispatch: %w", err)
	}
	var state peer.PrimaryState
	if err = json.Unmarshal(stateJSON, &state); err != nil {
		return nil, fmt.Errorf("decode current Primary for permission dispatch: %w", err)
	}
	if state.PeerID == "" || string(state.PeerID) != request.RecipientPeerID {
		return nil, peer.ErrStalePrimary
	}
	effective, _, _, err := authorityTimeFloor(ctx, w.conn, request.DollID, observed)
	if err != nil {
		return nil, err
	}
	if _, err = w.conn.ExecContext(ctx, `INSERT INTO peer_authority_clock(doll_id,high_water_at) VALUES(?,?) ON CONFLICT(doll_id) DO UPDATE SET high_water_at=excluded.high_water_at`, request.DollID, effective.Format(time.RFC3339Nano)); err != nil {
		return nil, err
	}

	var decisions []peer.AuthorityDecision
	rows, err := w.conn.QueryContext(ctx, `SELECT decision_json FROM peer_authority_decisions WHERE doll_id=? ORDER BY sequence`, request.DollID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var data []byte
		var value peer.AuthorityDecision
		if err = rows.Scan(&data); err != nil || json.Unmarshal(data, &value) != nil {
			rows.Close()
			return nil, peer.ErrInvalidDecision
		}
		decisions = append(decisions, value)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	events, err := listDelegationEventsConn(ctx, w.conn, request.DollID)
	if err != nil {
		return nil, err
	}
	delegations, err := peer.ReplayDelegations(events)
	if err != nil {
		return nil, err
	}
	consumptions, err := listApprovalConsumptionsConn(ctx, w.conn, request.DollID)
	if err != nil {
		return nil, err
	}
	query := peer.AuthorityQuery{Subject: peer.AuthoritySubject{DollID: request.DollID}, Action: scope, CorrelationID: string(request.ID), AttemptID: permissionrequest.ExecutionAttemptID(request.ID), At: effective}
	current, err := peer.ReconcileAuthority(decisions, delegations, consumptions, query)
	if err != nil {
		return nil, err
	}
	pending, err := pendingAuthorityVerificationConn(ctx, w.conn, request.DollID, query.Subject, query.Action, effective)
	if err != nil {
		return nil, err
	}
	if len(pending) > 0 {
		return nil, fmt.Errorf("%w: imported prohibition requires verification", permissionrequest.ErrUnauthorized)
	}
	if current.Effect == peer.EffectiveProhibit {
		return nil, fmt.Errorf("%w: action prohibited by %s", permissionrequest.ErrUnauthorized, current.BasisDecisionID)
	}

	var sequence int
	if err = w.conn.QueryRowContext(ctx, `SELECT COALESCE(MAX(sequence),0)+1 FROM peer_authority_decisions WHERE doll_id=?`, request.DollID).Scan(&sequence); err != nil {
		return nil, err
	}
	decisionID := permissionrequest.ApprovalDecisionID(request.ID)
	decision := peer.AuthorityDecision{SchemaVersion: peer.SchemaVersion, DecisionID: decisionID, IssuerPeerID: state.PeerID,
		IssuerRoleAtIssue: peer.IssuerPrimaryPeer, Subject: peer.AuthoritySubject{DollID: request.DollID}, Action: scope,
		Effect: peer.EffectAllow, Use: peer.GrantOneTime, CorrelationID: string(request.ID), IssuedAt: effective,
		TieBreaker: fmt.Sprintf("%020d", sequence), Provenance: "authenticated-permission-request:" + string(request.ID), Assurance: peer.AssuranceAccount}
	if err = decision.Validate(); err != nil {
		return nil, err
	}
	consumption := peer.ApprovalConsumption{SchemaVersion: peer.SchemaVersion, ConsumptionID: permissionrequest.ApprovalConsumptionID(request.ID),
		DecisionID: decisionID, CorrelationID: string(request.ID), AttemptID: permissionrequest.ExecutionAttemptID(request.ID), ConsumedAt: effective,
		Provenance: "core:permission-continuation-dispatch"}
	if err = consumption.Validate(); err != nil {
		return nil, err
	}
	decisionJSON, _ := json.Marshal(decision)
	consumptionJSON, _ := json.Marshal(consumption)
	if _, err = w.conn.ExecContext(ctx, `INSERT INTO peer_authority_decisions(doll_id,sequence,decision_id,issued_at,tie_breaker,decision_json) VALUES(?,?,?,?,?,?)`, request.DollID, sequence, decision.DecisionID, decision.IssuedAt.Format(time.RFC3339Nano), decision.TieBreaker, decisionJSON); err != nil {
		return nil, err
	}
	if _, err = w.conn.ExecContext(ctx, `INSERT INTO peer_approval_consumptions(doll_id,consumption_id,decision_id,correlation_id,attempt_id,consumed_at,consumption_json) VALUES(?,?,?,?,?,?,?)`, request.DollID, consumption.ConsumptionID, consumption.DecisionID, consumption.CorrelationID, consumption.AttemptID, consumption.ConsumedAt.Format(time.RFC3339Nano), consumptionJSON); err != nil {
		return nil, err
	}
	result, err := w.conn.ExecContext(ctx, `UPDATE permission_requests SET continuation_status=?,continuation_updated_at=? WHERE request_id=? AND status=? AND continuation_status=?`, permissionrequest.ContinuationRunning, formatTime(effective), request.ID, permissionrequest.StatusApproved, permissionrequest.ContinuationClaimed)
	if err != nil {
		return nil, err
	}
	if changed, _ := result.RowsAffected(); changed != 1 {
		return nil, permissionrequest.ErrInvalidTransition
	}
	if err = w.commit(ctx); err != nil {
		return nil, err
	}
	return &consumption, nil
}

func (s *store) CommitReusablePermissionContinuationDispatch(ctx context.Context, id permissionrequest.ID, observed time.Time) error {
	w, err := s.beginImmediatePeerWrite(ctx)
	if err != nil {
		return err
	}
	defer w.rollback(context.Background())
	request, err := scanPermissionRequest(w.conn.QueryRowContext(ctx, `SELECT `+permissionRequestColumns+` FROM permission_requests WHERE request_id=?`, id))
	if err != nil {
		return err
	}
	if request.Status != permissionrequest.StatusApproved || request.ApprovalUse != peer.GrantReusable || request.ContinuationStatus != permissionrequest.ContinuationClaimed || request.ResolvingAuthority != request.RecipientPeerID {
		return permissionrequest.ErrInvalidTransition
	}
	var arguments map[string]any
	if json.Unmarshal(request.Arguments, &arguments) != nil {
		return permissionrequest.ErrInvalidRequest
	}
	scope, err := peer.CanonicalActionScope(request.Capability, request.Operation, arguments)
	if err != nil {
		return err
	}
	var stateJSON []byte
	if err = w.conn.QueryRowContext(ctx, `SELECT state_json FROM peer_primary_state WHERE doll_id=?`, request.DollID).Scan(&stateJSON); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return peer.ErrStalePrimary
		}
		return err
	}
	var state peer.PrimaryState
	if json.Unmarshal(stateJSON, &state) != nil {
		return peer.ErrInvalidDecision
	}
	if string(state.PeerID) != request.RecipientPeerID {
		return peer.ErrStalePrimary
	}
	effective, _, _, err := authorityTimeFloor(ctx, w.conn, request.DollID, observed)
	if err != nil {
		return err
	}
	if _, err = w.conn.ExecContext(ctx, `INSERT INTO peer_authority_clock(doll_id,high_water_at) VALUES(?,?) ON CONFLICT(doll_id) DO UPDATE SET high_water_at=excluded.high_water_at`, request.DollID, effective.Format(time.RFC3339Nano)); err != nil {
		return err
	}
	var decisions []peer.AuthorityDecision
	rows, err := w.conn.QueryContext(ctx, `SELECT decision_json FROM peer_authority_decisions WHERE doll_id=? ORDER BY sequence`, request.DollID)
	if err != nil {
		return err
	}
	for rows.Next() {
		var data []byte
		var value peer.AuthorityDecision
		if rows.Scan(&data) != nil || json.Unmarshal(data, &value) != nil {
			rows.Close()
			return peer.ErrInvalidDecision
		}
		decisions = append(decisions, value)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	events, err := listDelegationEventsConn(ctx, w.conn, request.DollID)
	if err != nil {
		return err
	}
	delegations, err := peer.ReplayDelegations(events)
	if err != nil {
		return err
	}
	consumptions, err := listApprovalConsumptionsConn(ctx, w.conn, request.DollID)
	if err != nil {
		return err
	}
	authority, err := peer.ReconcileAuthority(decisions, delegations, consumptions, peer.AuthorityQuery{Subject: peer.AuthoritySubject{DollID: request.DollID}, Action: scope, RequireExplicitApproval: true, At: effective})
	if err != nil {
		return err
	}
	pending, err := pendingAuthorityVerificationConn(ctx, w.conn, request.DollID, peer.AuthoritySubject{DollID: request.DollID}, scope, effective)
	if err != nil {
		return err
	}
	if len(pending) > 0 {
		return permissionrequest.ErrUnauthorized
	}
	if authority.Effect != peer.EffectiveAllow || authority.DefaultAutonomy {
		// Persist the final observation even on rejection. Otherwise a later
		// wall-clock rollback, including after restart, could revive this grant.
		if err = w.commit(ctx); err != nil {
			return err
		}
		return permissionrequest.ErrUnauthorized
	}
	result, err := w.conn.ExecContext(ctx, `UPDATE permission_requests SET continuation_status=?,continuation_updated_at=? WHERE request_id=? AND continuation_status=?`, permissionrequest.ContinuationRunning, formatTime(effective), request.ID, permissionrequest.ContinuationClaimed)
	if err != nil {
		return err
	}
	if changed, _ := result.RowsAffected(); changed != 1 {
		return permissionrequest.ErrInvalidTransition
	}
	return w.commit(ctx)
}

func (s *store) CompletePermissionContinuation(ctx context.Context, id permissionrequest.ID, status permissionrequest.ContinuationStatus, resultJSON json.RawMessage, at time.Time) (bool, error) {
	result, err := s.db.ExecContext(ctx, `UPDATE permission_requests
		SET continuation_status = ?, continuation_result_json = ?, continuation_updated_at = ?,
			notification_status = ?, notification_lease_until = NULL, notification_delivered_at = NULL, notification_error = ''
		WHERE request_id = ? AND continuation_status IN (?,?)`, status, string(resultJSON), formatTime(at), permissionrequest.NotificationPending, id, permissionrequest.ContinuationRunning, permissionrequest.ContinuationClaimed)
	if err != nil {
		return false, fmt.Errorf("complete permission continuation: %w", err)
	}
	changed, err := result.RowsAffected()
	return changed == 1, err
}

func (s *store) RecoverInterruptedPermissionContinuations(ctx context.Context, ambiguousResult json.RawMessage, at time.Time) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("recover interrupted permission continuations: %w", err)
	}
	defer tx.Rollback()
	claimed, err := tx.ExecContext(ctx, `UPDATE permission_requests SET continuation_status = ?, continuation_updated_at = ?
		WHERE status = ? AND continuation_status = ?`, permissionrequest.ContinuationReady, formatTime(at),
		permissionrequest.StatusApproved, permissionrequest.ContinuationClaimed)
	if err != nil {
		return 0, fmt.Errorf("recover claimed permission continuations: %w", err)
	}
	approved, err := tx.ExecContext(ctx, `UPDATE permission_requests SET continuation_status = ?, continuation_result_json = ?,
		continuation_updated_at = ?, notification_status = ?, notification_lease_until = NULL,
		notification_delivered_at = NULL, notification_error = ''
		WHERE status = ? AND continuation_status = ?`, permissionrequest.ContinuationFailed, string(ambiguousResult), formatTime(at),
		permissionrequest.NotificationPending, permissionrequest.StatusApproved, permissionrequest.ContinuationRunning)
	if err != nil {
		return 0, fmt.Errorf("recover interrupted approved continuation: %w", err)
	}
	denied, err := tx.ExecContext(ctx, `UPDATE permission_requests SET continuation_status = ?, continuation_updated_at = ?
		WHERE status = ? AND continuation_status = ?`, permissionrequest.ContinuationDenied, formatTime(at),
		permissionrequest.StatusDenied, permissionrequest.ContinuationRunning)
	if err != nil {
		return 0, fmt.Errorf("recover interrupted denied continuation: %w", err)
	}
	approvedCount, err := approved.RowsAffected()
	if err != nil {
		return 0, err
	}
	deniedCount, err := denied.RowsAffected()
	if err != nil {
		return 0, err
	}
	if err = tx.Commit(); err != nil {
		return 0, fmt.Errorf("recover interrupted permission continuations commit: %w", err)
	}
	claimedCount, err := claimed.RowsAffected()
	if err != nil {
		return 0, err
	}
	return approvedCount + deniedCount + claimedCount, nil
}

func (s *store) ListPermissionOutcomeNotifications(ctx context.Context, now time.Time) ([]*permissionrequest.Request, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+permissionRequestColumns+` FROM permission_requests
		WHERE continuation_status IN (?, ?) AND (notification_status = ? OR (notification_status = ? AND notification_lease_until <= ?))
		ORDER BY continuation_updated_at, request_id`, permissionrequest.ContinuationSucceeded, permissionrequest.ContinuationFailed,
		permissionrequest.NotificationPending, permissionrequest.NotificationDelivering, formatTime(now))
	if err != nil {
		return nil, fmt.Errorf("list permission outcome notifications: %w", err)
	}
	defer rows.Close()
	var values []*permissionrequest.Request
	for rows.Next() {
		value, scanErr := scanPermissionRequest(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		values = append(values, value)
	}
	return values, rows.Err()
}

func (s *store) ClaimPermissionOutcomeNotification(ctx context.Context, id permissionrequest.ID, now, leaseUntil time.Time) (bool, error) {
	result, err := s.db.ExecContext(ctx, `UPDATE permission_requests SET notification_status = ?, notification_lease_until = ?,
		notification_attempts = notification_attempts + 1, notification_error = '' WHERE request_id = ? AND
		(notification_status = ? OR (notification_status = ? AND notification_lease_until <= ?))`, permissionrequest.NotificationDelivering,
		formatTime(leaseUntil), id, permissionrequest.NotificationPending, permissionrequest.NotificationDelivering, formatTime(now))
	if err != nil {
		return false, fmt.Errorf("claim permission outcome notification: %w", err)
	}
	changed, err := result.RowsAffected()
	return changed == 1, err
}

func (s *store) CompletePermissionOutcomeNotification(ctx context.Context, id permissionrequest.ID, at time.Time) (bool, error) {
	result, err := s.db.ExecContext(ctx, `UPDATE permission_requests SET notification_status = ?, notification_lease_until = NULL,
		notification_delivered_at = ?, notification_error = '' WHERE request_id = ? AND notification_status = ?`,
		permissionrequest.NotificationDelivered, formatTime(at), id, permissionrequest.NotificationDelivering)
	if err != nil {
		return false, fmt.Errorf("complete permission outcome notification: %w", err)
	}
	changed, err := result.RowsAffected()
	return changed == 1, err
}

func (s *store) ReleasePermissionOutcomeNotification(ctx context.Context, id permissionrequest.ID, message string, _ time.Time) (bool, error) {
	result, err := s.db.ExecContext(ctx, `UPDATE permission_requests SET notification_status = ?, notification_lease_until = NULL,
		notification_error = ? WHERE request_id = ? AND notification_status = ?`, permissionrequest.NotificationPending, message, id, permissionrequest.NotificationDelivering)
	if err != nil {
		return false, fmt.Errorf("release permission outcome notification: %w", err)
	}
	changed, err := result.RowsAffected()
	return changed == 1, err
}

func scanPermissionRequest(row rowScanner) (*permissionrequest.Request, error) {
	var value permissionrequest.Request
	var arguments, createdAt, expiresAt, correlation, continuationResult string
	var resolvedAt, continuationUpdatedAt, notificationLeaseUntil, notificationDeliveredAt sql.NullString
	err := row.Scan(&value.ID, &value.DollID, &value.RecipientPeerID, &value.Origin, &value.Action, &value.Question,
		&value.Capability, &value.Operation, &arguments, &value.Status, &createdAt, &expiresAt, &resolvedAt,
		&value.ResolvingAuthority, &value.ApprovalUse, &correlation, &value.ContinuationStatus, &continuationResult, &continuationUpdatedAt,
		&value.NotificationStatus, &notificationLeaseUntil, &notificationDeliveredAt, &value.NotificationAttempts, &value.NotificationError)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, permissionrequest.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	// M8.3 approved continuations predate approval_use. Their only possible
	// meaning is the original approve-once decision; preserve it across the
	// additive M8.4 schema upgrade rather than stranding the continuation.
	if value.Status == permissionrequest.StatusApproved && value.ApprovalUse == "" {
		value.ApprovalUse = peer.GrantOneTime
	}
	value.Arguments = json.RawMessage(arguments)
	value.ContinuationResult = json.RawMessage(continuationResult)
	if err := json.Unmarshal([]byte(correlation), &value.Correlation); err != nil {
		return nil, fmt.Errorf("decode permission request correlation: %w", err)
	}
	value.CreatedAt, err = time.Parse(time.RFC3339Nano, createdAt)
	if err != nil {
		return nil, fmt.Errorf("decode permission request created_at: %w", err)
	}
	value.ExpiresAt, err = time.Parse(time.RFC3339Nano, expiresAt)
	if err != nil {
		return nil, fmt.Errorf("decode permission request expires_at: %w", err)
	}
	if resolvedAt.Valid {
		resolved, parseErr := time.Parse(time.RFC3339Nano, resolvedAt.String)
		if parseErr != nil {
			return nil, fmt.Errorf("decode permission request resolved_at: %w", parseErr)
		}
		value.ResolvedAt = &resolved
	}
	if continuationUpdatedAt.Valid {
		updated, parseErr := time.Parse(time.RFC3339Nano, continuationUpdatedAt.String)
		if parseErr != nil {
			return nil, fmt.Errorf("decode permission continuation_updated_at: %w", parseErr)
		}
		value.ContinuationUpdatedAt = &updated
	}
	if notificationLeaseUntil.Valid {
		parsed, parseErr := time.Parse(time.RFC3339Nano, notificationLeaseUntil.String)
		if parseErr != nil {
			return nil, parseErr
		}
		value.NotificationLeaseUntil = &parsed
	}
	if notificationDeliveredAt.Valid {
		parsed, parseErr := time.Parse(time.RFC3339Nano, notificationDeliveredAt.String)
		if parseErr != nil {
			return nil, parseErr
		}
		value.NotificationDeliveredAt = &parsed
	}
	return &value, nil
}
