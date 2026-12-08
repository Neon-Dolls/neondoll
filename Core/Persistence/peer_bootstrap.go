package persistence

import (
	"context"
	"encoding/json"
	peer "github.com/Neon-Dolls/neondoll/Core/Peer"
	"time"
)

func (s *store) BootstrapPrimary(ctx context.Context, dollID string, identity peer.Identity, binding peer.Binding, relationship peer.Relationship, description *peer.RelationshipDescription, credential peer.PeerCredential, event peer.PrimaryEvent) (peer.PrimaryState, error) {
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
	identityJSON, _ := json.Marshal(identity)
	bindingJSON, _ := json.Marshal(binding)
	relJSON, _ := json.Marshal(relationship)
	var descJSON any
	var descRevision uint64
	if description != nil {
		descJSON, _ = json.Marshal(description)
		descRevision = description.Revision
	}
	if _, err = w.conn.ExecContext(ctx, `INSERT INTO peer_identities(doll_id,peer_id,identity_json) VALUES(?,?,?)`, dollID, identity.ID, identityJSON); err != nil {
		return peer.PrimaryState{}, err
	}
	if _, err = w.conn.ExecContext(ctx, `INSERT INTO peer_bindings(doll_id,binding_id,peer_id,gateway_instance,transport,account_namespace,account_subject,binding_json) VALUES(?,?,?,?,?,?,?,?)`, dollID, binding.BindingID, binding.PeerID, binding.Evidence.GatewayInstance, binding.Evidence.Transport, binding.Claim.Namespace, binding.Claim.Subject, bindingJSON); err != nil {
		return peer.PrimaryState{}, err
	}
	if _, err = w.conn.ExecContext(ctx, `INSERT INTO peer_relationships(doll_id,peer_id,relationship_json,description_json,description_revision,state_revision,ended_at) VALUES(?,?,?,?,?,?,NULL)`, dollID, identity.ID, relJSON, descJSON, descRevision, relationship.StateRevision); err != nil {
		return peer.PrimaryState{}, err
	}
	if _, err = w.conn.ExecContext(ctx, `INSERT INTO peer_credentials(doll_id,credential_id,peer_id,method,secret,created_at,last_totp_step) VALUES(?,?,?,?,?,?,0)`, dollID, credential.CredentialID, identity.ID, credential.Method, credential.Secret, credential.CreatedAt.Format(time.RFC3339Nano)); err != nil {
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
