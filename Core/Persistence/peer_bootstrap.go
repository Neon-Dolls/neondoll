package persistence

import (
	"context"
	peer "github.com/Neon-Dolls/neondoll/Core/Peer"
	"time"
)

func (s *store) BootstrapPrimary(ctx context.Context, dollID string, peerID peer.ID, credential peer.PeerCredential, event peer.PrimaryEvent) (peer.PrimaryState, error) {
	w, err := s.beginImmediatePeerWrite(ctx)
	if err != nil {
		return peer.PrimaryState{}, err
	}
	defer w.rollback(context.Background())
	var count int
	if err = w.conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM peer_primary_events WHERE doll_id=?`, dollID).Scan(&count); err != nil || count != 0 {
		if err == nil {
			err = peer.ErrStalePrimary
		}
		return peer.PrimaryState{}, err
	}
	var active int
	if err = w.conn.QueryRowContext(ctx, `SELECT 1 FROM peer_relationships WHERE doll_id=? AND peer_id=? AND ended_at IS NULL`, dollID, peerID).Scan(&active); err != nil {
		return peer.PrimaryState{}, peer.ErrRelationshipEnded
	}
	if _, err = w.conn.ExecContext(ctx, `INSERT INTO peer_credentials(doll_id,credential_id,peer_id,method,secret,created_at,last_totp_step) VALUES(?,?,?,?,?,?,0)`, dollID, credential.CredentialID, peerID, credential.Method, credential.Secret, credential.CreatedAt.Format(time.RFC3339Nano)); err != nil {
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
