package persistence

import (
	"context"
	"database/sql"
	"encoding/json"
	peer "github.com/Neon-Dolls/neondoll/Core/Peer"
	"time"
)

func (s *store) BootstrapPrimary(ctx context.Context, dollID string, identity *peer.Identity, binding *peer.Binding, relationship *peer.Relationship, description *peer.RelationshipDescription, credential peer.PeerCredential, event peer.PrimaryEvent) (peer.PrimaryState, error) {
	w, err := s.beginImmediatePeerWrite(ctx)
	if err != nil {
		return peer.PrimaryState{}, err
	}
	defer w.rollback(context.Background())
	var migrationStatus string
	if migrationErr := w.conn.QueryRowContext(ctx, `SELECT status FROM dollcard_full_migrations WHERE doll_id=?`, dollID).Scan(&migrationStatus); migrationErr == nil && migrationStatus != string(MigrationActive) {
		return peer.PrimaryState{}, peer.ErrStalePrimary
	} else if migrationErr != nil && migrationErr != sql.ErrNoRows {
		return peer.PrimaryState{}, migrationErr
	}
	var count int
	if err = w.conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM peer_primary_events WHERE doll_id=?`, dollID).Scan(&count); err != nil || count != 0 {
		if err == nil {
			err = peer.ErrStalePrimary
		}
		return peer.PrimaryState{}, err
	}
	peerID := credential.PeerID
	if identity != nil {
		if binding == nil || relationship == nil || identity.ID != peerID || binding.PeerID != peerID || relationship.PeerID != peerID {
			return peer.PrimaryState{}, peer.ErrInvalidRelationship
		}
		identityJSON, _ := json.Marshal(identity)
		if _, err = w.conn.ExecContext(ctx, `INSERT INTO peer_identities(doll_id,peer_id,identity_json) VALUES(?,?,?)`, dollID, peerID, identityJSON); err != nil {
			return peer.PrimaryState{}, err
		}
		if err = insertPeerBinding(ctx, w.conn, dollID, *binding); err != nil {
			return peer.PrimaryState{}, err
		}
		if err = insertPeerRelationship(ctx, w.conn, dollID, *relationship, description); err != nil {
			return peer.PrimaryState{}, err
		}
	} else {
		if binding == nil || binding.PeerID != peerID {
			return peer.PrimaryState{}, peer.ErrInsufficientAssurance
		}
		var bound peer.ID
		var revokedAt sql.NullString
		if err = w.conn.QueryRowContext(ctx, `SELECT peer_id,revoked_at FROM peer_bindings WHERE doll_id=? AND binding_id=?`, dollID, binding.BindingID).Scan(&bound, &revokedAt); err != nil || bound != peerID || revokedAt.Valid {
			return peer.PrimaryState{}, peer.ErrInsufficientAssurance
		}
		var active int
		if err = w.conn.QueryRowContext(ctx, `SELECT 1 FROM peer_relationships WHERE doll_id=? AND peer_id=? AND ended_at IS NULL`, dollID, peerID).Scan(&active); err != nil {
			return peer.PrimaryState{}, peer.ErrRelationshipEnded
		}
	}
	if _, err = w.conn.ExecContext(ctx, `INSERT INTO peer_credentials(doll_id,credential_id,peer_id,method,secret,created_at,last_totp_step,fingerprint) VALUES(?,?,?,?,?,?,0,?)`, dollID, credential.CredentialID, peerID, credential.Method, credential.Secret, credential.CreatedAt.Format(time.RFC3339Nano), credential.Fingerprint); err != nil {
		return peer.PrimaryState{}, err
	}
	state, err := applyPrimaryEventConn(ctx, w.conn, dollID, event, "")
	if err != nil {
		return peer.PrimaryState{}, err
	}
	if err = w.commit(ctx); err != nil {
		return peer.PrimaryState{}, err
	}
	return state, nil
}
