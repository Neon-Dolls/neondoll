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

func (s *store) ConsumeVerifiedPrimaryEvent(ctx context.Context, dollID string, event peer.PrimaryEvent, expected string, auth peer.CredentialAuthorization) (peer.PrimaryState, error) {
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
		if event.Type != peer.PrimaryReleaseGrant || auth.ReleaseRequestID != expected {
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
	if json.Unmarshal(evidenceJSON, &evidence) != nil || !evidence.AuthenticatedAt.Equal(auth.AuthenticatedAt) {
		return peer.PrimaryState{}, peer.ErrInsufficientAssurance
	}
	if peer.CredentialMethod(method) == peer.CredentialTOTP {
		if auth.TOTPStep <= lastStep {
			return peer.PrimaryState{}, peer.ErrCredentialReplay
		}
		if _, err = write.conn.ExecContext(ctx, `UPDATE peer_credentials SET last_totp_step=? WHERE doll_id=? AND credential_id=? AND last_totp_step=? AND revoked_at IS NULL`, auth.TOTPStep, dollID, auth.CredentialID, lastStep); err != nil {
			return peer.PrimaryState{}, err
		}
	}
	if _, err = write.conn.ExecContext(ctx, `INSERT INTO peer_verification_consumptions(doll_id,nonce,credential_id,operation,consumed_at) VALUES(?,?,?,?,?)`, dollID, auth.Nonce, auth.CredentialID, auth.Operation, event.At.UTC().Format(time.RFC3339Nano)); err != nil {
		return peer.PrimaryState{}, peer.ErrCredentialReplay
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

func (s *store) CreatePeerCredential(ctx context.Context, dollID string, value peer.PeerCredential) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO peer_credentials(doll_id,credential_id,peer_id,method,secret,created_at,last_totp_step) VALUES(?,?,?,?,?,?,?)`, dollID, value.CredentialID, value.PeerID, value.Method, value.Secret, value.CreatedAt.UTC().Format(time.RFC3339Nano), value.LastTOTPStep)
	return err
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

func (s *store) RevokePeerCredential(ctx context.Context, dollID, id string, at time.Time) (bool, error) {
	r, err := s.db.ExecContext(ctx, `UPDATE peer_credentials SET revoked_at=? WHERE doll_id=? AND credential_id=? AND revoked_at IS NULL`, at.UTC().Format(time.RFC3339Nano), dollID, id)
	if err != nil {
		return false, err
	}
	n, err := r.RowsAffected()
	return n == 1, err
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
