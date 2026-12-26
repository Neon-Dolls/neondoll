package persistence

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	peer "github.com/Neon-Dolls/neondoll/Core/Peer"
)

func (s *store) ListPendingImportedAuthority(ctx context.Context, dollID string) ([]peer.AuthorityDecision, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT u.record_json FROM dollcard_unverified_records u
		WHERE u.doll_id=? AND u.kind='authority' AND NOT EXISTS (
			SELECT 1 FROM dollcard_authority_resolutions r WHERE r.doll_id=u.doll_id AND r.record_id=u.record_id)
		ORDER BY u.record_id`, dollID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []peer.AuthorityDecision
	for rows.Next() {
		var data []byte
		if err = rows.Scan(&data); err != nil {
			return nil, err
		}
		var envelope PortableQuarantinedRecord
		versions := []json.RawMessage{data}
		if json.Unmarshal(data, &envelope) == nil && envelope.Kind == "authority" && len(envelope.Versions) > 0 {
			versions = envelope.Versions
		}
		for _, raw := range versions {
			var decision peer.AuthorityDecision
			if json.Unmarshal(raw, &decision) != nil || decision.Validate() != nil {
				return nil, peer.ErrInvalidDecision
			}
			result = append(result, decision)
		}
	}
	return result, rows.Err()
}

func (s *store) ResolvePendingImportedAuthority(ctx context.Context, dollID, recordID, resolution, resolutionDecisionID, expectedPrimaryEventID string, actor peer.InteractionAttributionSnapshot, at time.Time) error {
	if recordID == "" || (resolution != "dismiss" && resolution != "supersede") || (resolution == "supersede") != (resolutionDecisionID != "") {
		return peer.ErrInvalidDecision
	}
	w, err := s.beginImmediatePeerWrite(ctx)
	if err != nil {
		return err
	}
	defer w.rollback(context.Background())
	var stateJSON []byte
	if err = w.conn.QueryRowContext(ctx, `SELECT state_json FROM peer_primary_state WHERE doll_id=? AND last_event_id=?`, dollID, expectedPrimaryEventID).Scan(&stateJSON); err != nil {
		return peer.ErrStalePrimary
	}
	var state peer.PrimaryState
	if json.Unmarshal(stateJSON, &state) != nil || state.PeerID == "" || state.PeerID != actor.PeerID {
		return peer.ErrInsufficientAssurance
	}
	if err = validateAuthorityActorConn(ctx, w.conn, dollID, actor, at); err != nil {
		return err
	}
	var importedJSON []byte
	if err = w.conn.QueryRowContext(ctx, `SELECT record_json FROM dollcard_unverified_records WHERE doll_id=? AND kind='authority' AND record_id=?`, dollID, recordID).Scan(&importedJSON); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return peer.ErrInvalidDecision
		}
		return err
	}
	imported, err := decodeQuarantinedAuthority(importedJSON, recordID)
	if err != nil {
		return err
	}
	if resolution == "supersede" {
		var decisionJSON []byte
		if err = w.conn.QueryRowContext(ctx, `SELECT decision_json FROM peer_authority_decisions WHERE doll_id=? AND decision_id=?`, dollID, resolutionDecisionID).Scan(&decisionJSON); err != nil {
			return peer.ErrInvalidDecision
		}
		var replacement peer.AuthorityDecision
		if json.Unmarshal(decisionJSON, &replacement) != nil || replacement.IssuerPeerID != state.PeerID || replacement.IssuerRoleAtIssue != peer.IssuerPrimaryPeer {
			return peer.ErrInvalidDecision
		}
		for _, value := range imported {
			if replacement.Subject != value.Subject || replacement.Action != value.Action {
				return peer.ErrInvalidDecision
			}
		}
	}
	_, err = w.conn.ExecContext(ctx, `INSERT INTO dollcard_authority_resolutions(doll_id,record_id,resolution,resolution_decision_id,resolved_by,resolved_at) VALUES(?,?,?,?,?,?)`, dollID, recordID, resolution, nullableString(resolutionDecisionID), actor.PeerID, at.UTC().Format(time.RFC3339Nano))
	if err != nil {
		return mapPeerWriteError(err)
	}
	return w.commit(ctx)
}

func decodeQuarantinedAuthority(data []byte, recordID string) ([]peer.AuthorityDecision, error) {
	var direct peer.AuthorityDecision
	if json.Unmarshal(data, &direct) == nil && direct.Validate() == nil {
		if direct.DecisionID != recordID {
			return nil, peer.ErrInvalidDecision
		}
		return []peer.AuthorityDecision{direct}, nil
	}
	var envelope PortableQuarantinedRecord
	if json.Unmarshal(data, &envelope) != nil || envelope.Kind != "authority" || envelope.RecordID != recordID || len(envelope.Versions) == 0 {
		return nil, peer.ErrInvalidDecision
	}
	result := make([]peer.AuthorityDecision, 0, len(envelope.Versions))
	for _, raw := range envelope.Versions {
		var value peer.AuthorityDecision
		if json.Unmarshal(raw, &value) != nil || value.Validate() != nil || value.DecisionID != recordID {
			return nil, peer.ErrInvalidDecision
		}
		result = append(result, value)
	}
	return result, nil
}

func nullableString(value string) any {
	if value == "" {
		return nil
	}
	return value
}
