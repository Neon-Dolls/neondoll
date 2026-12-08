package persistence

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	peer "github.com/Neon-Dolls/neondoll/Core/Peer"
)

func (s *store) MutatePeerCredential(ctx context.Context, dollID string, m peer.CredentialMutation) (peer.PeerCredential, error) {
	w, err := s.beginImmediatePeerWrite(ctx)
	if err != nil {
		return peer.PeerCredential{}, err
	}
	defer w.rollback(context.Background())
	var bindingPeer peer.ID
	var revoked sql.NullString
	if err = w.conn.QueryRowContext(ctx, `SELECT peer_id,revoked_at FROM peer_bindings WHERE doll_id=? AND binding_id=?`, dollID, m.BindingID).Scan(&bindingPeer, &revoked); err != nil || revoked.Valid || bindingPeer != m.PeerID {
		return peer.PeerCredential{}, peer.ErrInsufficientAssurance
	}
	var evidenceJSON []byte
	if err = w.conn.QueryRowContext(ctx, `SELECT evidence_json FROM peer_evidence WHERE doll_id=? AND evidence_id=?`, dollID, m.EvidenceID).Scan(&evidenceJSON); err != nil {
		return peer.PeerCredential{}, peer.ErrInsufficientAssurance
	}
	var evidence peer.TransportEvidence
	if json.Unmarshal(evidenceJSON, &evidence) != nil || !evidence.AuthenticatedAt.Equal(m.AuthenticatedAt) || evidence.FreshUntil == nil || !evidence.FreshUntil.After(m.At) {
		return peer.PeerCredential{}, peer.ErrInsufficientAssurance
	}
	var active int
	if err = w.conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM peer_credentials WHERE doll_id=? AND peer_id=? AND revoked_at IS NULL`, dollID, m.PeerID).Scan(&active); err != nil {
		return peer.PeerCredential{}, err
	}
	if active > 0 {
		if m.Proof == nil {
			return peer.PeerCredential{}, peer.ErrInvalidCredential
		}
		if err = consumeCredentialProof(ctx, w.conn, dollID, m.PeerID, *m.Proof, m.At, "credential.mutate"); err != nil {
			return peer.PeerCredential{}, err
		}
	}
	result := peer.PeerCredential{}
	if m.Add != nil {
		if m.Add.PeerID != m.PeerID || m.Add.CredentialID == "" || len(m.Add.Secret) == 0 {
			return result, peer.ErrInvalidCredential
		}
		if _, err = w.conn.ExecContext(ctx, `INSERT INTO peer_credentials(doll_id,credential_id,peer_id,method,secret,created_at,last_totp_step) VALUES(?,?,?,?,?,?,0)`, dollID, m.Add.CredentialID, m.PeerID, m.Add.Method, m.Add.Secret, m.Add.CreatedAt.UTC().Format(time.RFC3339Nano)); err != nil {
			return result, err
		}
		result = *m.Add
		active++
	}
	if m.RevokeCredentialID != "" {
		r, e := w.conn.ExecContext(ctx, `UPDATE peer_credentials SET revoked_at=? WHERE doll_id=? AND peer_id=? AND credential_id=? AND revoked_at IS NULL`, m.At.UTC().Format(time.RFC3339Nano), dollID, m.PeerID, m.RevokeCredentialID)
		if e != nil {
			return result, e
		}
		changed, _ := r.RowsAffected()
		if changed != 1 {
			return result, peer.ErrInvalidCredential
		}
		active--
	}
	if active < 1 {
		return result, peer.ErrInvalidCredential
	}
	if err = w.commit(ctx); err != nil {
		return result, err
	}
	return result, nil
}

func consumeCredentialProof(ctx context.Context, conn *sql.Conn, dollID string, owner peer.ID, auth peer.CredentialAuthorization, at time.Time, operation string) error {
	if auth.CredentialID == "" || auth.Nonce == "" || !auth.ExpiresAt.After(at) {
		return peer.ErrInvalidCredential
	}
	var peerID peer.ID
	var method string
	var secret []byte
	var revoked sql.NullString
	var last int64
	err := conn.QueryRowContext(ctx, `SELECT peer_id,method,secret,revoked_at,last_totp_step FROM peer_credentials WHERE doll_id=? AND credential_id=?`, dollID, auth.CredentialID).Scan(&peerID, &method, &secret, &revoked, &last)
	if err != nil || revoked.Valid || peerID != owner || !bytes.Equal(secret, auth.CredentialSecret) {
		return peer.ErrInvalidCredential
	}
	if peer.CredentialMethod(method) == peer.CredentialTOTP {
		if auth.TOTPStep <= last {
			return peer.ErrCredentialReplay
		}
		r, e := conn.ExecContext(ctx, `UPDATE peer_credentials SET last_totp_step=? WHERE doll_id=? AND credential_id=? AND last_totp_step=? AND revoked_at IS NULL`, auth.TOTPStep, dollID, auth.CredentialID, last)
		if e != nil {
			return e
		}
		n, _ := r.RowsAffected()
		if n != 1 {
			return peer.ErrCredentialReplay
		}
	}
	if _, err = conn.ExecContext(ctx, `INSERT INTO peer_verification_consumptions(doll_id,nonce,credential_id,operation,consumed_at) VALUES(?,?,?,?,?)`, dollID, auth.Nonce, auth.CredentialID, operation, at.UTC().Format(time.RFC3339Nano)); err != nil {
		return peer.ErrCredentialReplay
	}
	return nil
}

func (s *store) ConsumePrimaryDecision(ctx context.Context, dollID string, decision peer.PrimaryDecision, event peer.PrimaryEvent, auth peer.CredentialAuthorization) (peer.PrimaryState, error) {
	return s.consumeVerifiedPrimary(ctx, dollID, event, decision.ExpectedEventID, auth, &decision)
}
func (s *store) consumeVerifiedPrimary(ctx context.Context, dollID string, event peer.PrimaryEvent, expected string, auth peer.CredentialAuthorization, decision *peer.PrimaryDecision) (peer.PrimaryState, error) {
	if auth.Nonce == "" || auth.CredentialID == "" || auth.BindingID == "" || auth.EvidenceID == "" || !auth.ExpiresAt.After(event.At) {
		return peer.PrimaryState{}, peer.ErrInvalidCredential
	}
	if auth.ExpectedEventID != expected || auth.TargetPeerID != event.TargetPeerID {
		return peer.PrimaryState{}, peer.ErrInvalidCredential
	}
	switch auth.Operation {
	case peer.OperationPrimaryEstablish:
		if event.Type != peer.PrimaryEstablish {
			return peer.PrimaryState{}, peer.ErrInvalidCredential
		}
	case peer.OperationPrimaryRelease:
		if event.Type != peer.PrimaryReleaseGrant || auth.ReleaseRequestID == "" {
			return peer.PrimaryState{}, peer.ErrInvalidCredential
		}
	case peer.OperationPrimaryTransfer:
		if event.Type != peer.PrimaryTransfer {
			return peer.PrimaryState{}, peer.ErrInvalidCredential
		}
	default:
		return peer.PrimaryState{}, peer.ErrInvalidCredential
	}
	write, err := s.beginImmediatePeerWrite(ctx)
	if err != nil {
		return peer.PrimaryState{}, err
	}
	defer write.rollback(context.Background())
	if decision != nil {
		var data []byte
		var consumed sql.NullString
		if err = write.conn.QueryRowContext(ctx, `SELECT decision_json,consumed_at FROM peer_primary_decisions WHERE doll_id=? AND decision_id=?`, dollID, decision.DecisionID).Scan(&data, &consumed); err != nil || consumed.Valid {
			return peer.PrimaryState{}, peer.ErrPrimaryDecisionNotFound
		}
		var stored peer.PrimaryDecision
		if json.Unmarshal(data, &stored) != nil || stored.DecisionID != decision.DecisionID || stored.PeerID != decision.PeerID || stored.BindingID != decision.BindingID || stored.EvidenceID != decision.EvidenceID || !stored.AuthenticatedAt.Equal(decision.AuthenticatedAt) || stored.Operation != decision.Operation || stored.TargetPeerID != decision.TargetPeerID || stored.ExpectedEventID != decision.ExpectedEventID || stored.ReleaseRequestID != decision.ReleaseRequestID || !stored.ExpiresAt.Equal(decision.ExpiresAt) || !stored.ExpiresAt.After(event.At) {
			return peer.PrimaryState{}, peer.ErrInvalidCredential
		}
	}
	if auth.Operation == peer.OperationPrimaryRelease {
		var stateJSON []byte
		if err = write.conn.QueryRowContext(ctx, `SELECT state_json FROM peer_primary_state WHERE doll_id=?`, dollID).Scan(&stateJSON); err != nil {
			return peer.PrimaryState{}, err
		}
		var current peer.PrimaryState
		if json.Unmarshal(stateJSON, &current) != nil || !current.ReleaseRequested || current.ReleaseRequestEventID != auth.ReleaseRequestID {
			return peer.PrimaryState{}, peer.ErrStalePrimary
		}
	}
	var owner peer.ID
	var method string
	var secret []byte
	var revoked sql.NullString
	var lastStep int64
	err = write.conn.QueryRowContext(ctx, `SELECT peer_id,method,secret,revoked_at,last_totp_step FROM peer_credentials WHERE doll_id=? AND credential_id=?`, dollID, auth.CredentialID).Scan(&owner, &method, &secret, &revoked, &lastStep)
	if errors.Is(err, sql.ErrNoRows) || revoked.Valid || owner != event.ActorPeerID || !bytes.Equal(secret, auth.CredentialSecret) {
		return peer.PrimaryState{}, peer.ErrInvalidCredential
	}
	if err != nil {
		return peer.PrimaryState{}, err
	}
	var bindingPeer peer.ID
	var bindingRevoked sql.NullString
	if err = write.conn.QueryRowContext(ctx, `SELECT peer_id,revoked_at FROM peer_bindings WHERE doll_id=? AND binding_id=?`, dollID, auth.BindingID).Scan(&bindingPeer, &bindingRevoked); err != nil || bindingRevoked.Valid || bindingPeer != event.ActorPeerID {
		return peer.PrimaryState{}, peer.ErrInsufficientAssurance
	}
	var evidenceJSON []byte
	if err = write.conn.QueryRowContext(ctx, `SELECT evidence_json FROM peer_evidence WHERE doll_id=? AND evidence_id=?`, dollID, auth.EvidenceID).Scan(&evidenceJSON); err != nil {
		return peer.PrimaryState{}, peer.ErrInsufficientAssurance
	}
	var evidence peer.TransportEvidence
	if json.Unmarshal(evidenceJSON, &evidence) != nil || !evidence.AuthenticatedAt.Equal(auth.AuthenticatedAt) || evidence.FreshUntil == nil || !evidence.FreshUntil.After(event.At) {
		return peer.PrimaryState{}, peer.ErrInsufficientAssurance
	}
	if peer.CredentialMethod(method) == peer.CredentialTOTP {
		if auth.TOTPStep <= lastStep {
			return peer.PrimaryState{}, peer.ErrCredentialReplay
		}
		result, updateErr := write.conn.ExecContext(ctx, `UPDATE peer_credentials SET last_totp_step=? WHERE doll_id=? AND credential_id=? AND last_totp_step=? AND revoked_at IS NULL`, auth.TOTPStep, dollID, auth.CredentialID, lastStep)
		if updateErr != nil {
			return peer.PrimaryState{}, updateErr
		}
		changed, _ := result.RowsAffected()
		if changed != 1 {
			return peer.PrimaryState{}, peer.ErrCredentialReplay
		}
	}
	if _, err = write.conn.ExecContext(ctx, `INSERT INTO peer_verification_consumptions(doll_id,nonce,credential_id,operation,consumed_at) VALUES(?,?,?,?,?)`, dollID, auth.Nonce, auth.CredentialID, auth.Operation, event.At.UTC().Format(time.RFC3339Nano)); err != nil {
		return peer.PrimaryState{}, peer.ErrCredentialReplay
	}
	if decision != nil {
		result, e := write.conn.ExecContext(ctx, `UPDATE peer_primary_decisions SET consumed_at=? WHERE doll_id=? AND decision_id=? AND consumed_at IS NULL`, event.At.UTC().Format(time.RFC3339Nano), dollID, decision.DecisionID)
		if e != nil {
			return peer.PrimaryState{}, e
		}
		changed, _ := result.RowsAffected()
		if changed != 1 {
			return peer.PrimaryState{}, peer.ErrCredentialReplay
		}
	}
	next, err := applyPrimaryEventConn(ctx, write.conn, dollID, event, expected)
	if err != nil {
		return peer.PrimaryState{}, err
	}
	if err = write.commit(ctx); err != nil {
		return peer.PrimaryState{}, err
	}
	return next, nil
}

func (s *store) LoadPeerCredential(ctx context.Context, dollID, id string) (peer.PeerCredential, error) {
	var v peer.PeerCredential
	var created string
	var revoked sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT credential_id,peer_id,method,secret,created_at,revoked_at,last_totp_step FROM peer_credentials WHERE doll_id=? AND credential_id=?`, dollID, id).Scan(&v.CredentialID, &v.PeerID, &v.Method, &v.Secret, &created, &revoked, &v.LastTOTPStep)
	if errors.Is(err, sql.ErrNoRows) {
		return v, peer.ErrIdentityNotFound
	}
	if err != nil {
		return v, err
	}
	v.CreatedAt, err = time.Parse(time.RFC3339Nano, created)
	if err != nil {
		return v, err
	}
	if revoked.Valid {
		at, parseErr := time.Parse(time.RFC3339Nano, revoked.String)
		if parseErr != nil {
			return v, parseErr
		}
		v.RevokedAt = &at
	}
	return v, nil
}

func (s *store) ListPeerCredentials(ctx context.Context, dollID string, id peer.ID) ([]peer.PeerCredential, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT credential_id FROM peer_credentials WHERE doll_id=? AND peer_id=? ORDER BY created_at,credential_id`, dollID, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []peer.PeerCredential
	for rows.Next() {
		var cid string
		if err = rows.Scan(&cid); err != nil {
			return nil, err
		}
		v, e := s.LoadPeerCredential(ctx, dollID, cid)
		if e != nil {
			return nil, e
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func (s *store) PeerCredentialRateLimit(ctx context.Context, dollID string, id peer.ID, now time.Time) (bool, error) {
	var until sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT blocked_until FROM peer_verification_limits WHERE doll_id=? AND peer_id=?`, dollID, id).Scan(&until)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if !until.Valid {
		return true, nil
	}
	at, err := time.Parse(time.RFC3339Nano, until.String)
	return err == nil && !at.After(now), err
}
func (s *store) RecordPeerCredentialFailure(ctx context.Context, dollID string, id peer.ID, now time.Time) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO peer_verification_limits(doll_id,peer_id,failures,blocked_until) VALUES(?,?,1,NULL) ON CONFLICT(doll_id,peer_id) DO UPDATE SET failures=failures+1,blocked_until=CASE WHEN failures+1>=5 THEN ? ELSE blocked_until END`, dollID, id, now.Add(5*time.Minute).UTC().Format(time.RFC3339Nano))
	return err
}
func (s *store) ClearPeerCredentialFailures(ctx context.Context, dollID string, id peer.ID) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM peer_verification_limits WHERE doll_id=? AND peer_id=?`, dollID, id)
	return err
}
