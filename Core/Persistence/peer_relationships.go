package persistence

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	peer "github.com/Neon-Dolls/neondoll/Core/Peer"
)

func (s *store) RecognizePeer(ctx context.Context, dollID string, identity peer.Identity, binding peer.Binding, relationship peer.Relationship, description *peer.RelationshipDescription) error {
	if strings.TrimSpace(dollID) == "" || identity.Validate() != nil || binding.Validate() != nil || binding.PeerID != identity.ID || relationship.PeerID != identity.ID {
		return peer.ErrInvalidRelationship
	}
	write, err := s.beginImmediatePeerWrite(ctx)
	if err != nil {
		return err
	}
	defer write.rollback(context.Background())
	identityJSON, _ := json.Marshal(identity)
	if _, err = write.conn.ExecContext(ctx, `INSERT INTO peer_identities(doll_id,peer_id,identity_json) VALUES(?,?,?)`, dollID, identity.ID, identityJSON); err != nil {
		return mapPeerWriteError(err)
	}
	if err = insertPeerBinding(ctx, write.conn, dollID, binding); err != nil {
		return err
	}
	if err = insertPeerRelationship(ctx, write.conn, dollID, relationship, description); err != nil {
		return err
	}
	return write.commit(ctx)
}

func insertPeerRelationship(ctx context.Context, tx peerSQLExecutor, dollID string, relationship peer.Relationship, description *peer.RelationshipDescription) error {
	if relationship.StateRevision != 1 {
		return peer.ErrInvalidRelationship
	}
	relationshipJSON, err := json.Marshal(relationship)
	if err != nil {
		return err
	}
	var descriptionJSON any
	revision := uint64(0)
	if description != nil {
		if description.Validate() != nil || description.PeerID != relationship.PeerID {
			return peer.ErrInvalidRelationship
		}
		descriptionJSON, err = json.Marshal(description)
		if err != nil {
			return err
		}
		revision = description.Revision
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO peer_relationships(doll_id,peer_id,relationship_json,description_json,description_revision,state_revision,ended_at) VALUES(?,?,?,?,?,?,NULL)`, dollID, relationship.PeerID, relationshipJSON, descriptionJSON, revision, relationship.StateRevision)
	return mapPeerWriteError(err)
}

func (s *store) EstablishPeerRelationship(ctx context.Context, dollID string, relationship peer.Relationship, description *peer.RelationshipDescription, expected uint64) (peer.Relationship, *peer.RelationshipDescription, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return peer.Relationship{}, nil, false, err
	}
	defer tx.Rollback()
	var relationshipJSON []byte
	var descriptionJSON []byte
	var descriptionRevision, stateRevision uint64
	var ended sql.NullString
	err = tx.QueryRowContext(ctx, `SELECT relationship_json,description_json,description_revision,state_revision,ended_at FROM peer_relationships WHERE doll_id=? AND peer_id=?`, dollID, relationship.PeerID).Scan(&relationshipJSON, &descriptionJSON, &descriptionRevision, &stateRevision, &ended)
	if errors.Is(err, sql.ErrNoRows) {
		if expected != 0 {
			return peer.Relationship{}, nil, false, nil
		}
		relationship.StateRevision = 1
		if err = insertPeerRelationship(ctx, tx, dollID, relationship, description); err != nil {
			return peer.Relationship{}, nil, false, err
		}
		if err = tx.Commit(); err != nil {
			return peer.Relationship{}, nil, false, err
		}
		return relationship, description, true, nil
	} else if err != nil {
		return peer.Relationship{}, nil, false, err
	} else if !ended.Valid {
		current, currentDescription, decodeErr := decodeRelationship(relationshipJSON, descriptionJSON)
		current.StateRevision = stateRevision
		return current, currentDescription, false, decodeErr
	}
	if stateRevision != expected {
		return peer.Relationship{}, nil, false, nil
	}
	current, currentDescription, err := decodeRelationship(relationshipJSON, descriptionJSON)
	if err != nil {
		return peer.Relationship{}, nil, false, err
	}
	current.StateRevision = stateRevision + 1
	current.EndedAt = nil
	if relationship.Provenance != "" {
		current.Provenance = relationship.Provenance
	}
	if description != nil {
		description.Revision = descriptionRevision + 1
		currentDescription = description
	}
	newRelationshipJSON, _ := json.Marshal(current)
	var newDescriptionJSON any = descriptionJSON
	if currentDescription != nil {
		newDescriptionJSON, _ = json.Marshal(currentDescription)
		descriptionRevision = currentDescription.Revision
	}
	result, err := tx.ExecContext(ctx, `UPDATE peer_relationships SET relationship_json=?,description_json=?,description_revision=?,state_revision=?,ended_at=NULL WHERE doll_id=? AND peer_id=? AND ended_at IS NOT NULL AND state_revision=?`, newRelationshipJSON, newDescriptionJSON, descriptionRevision, current.StateRevision, dollID, relationship.PeerID, expected)
	if err != nil {
		return peer.Relationship{}, nil, false, err
	}
	if changed, _ := result.RowsAffected(); changed != 1 {
		return peer.Relationship{}, nil, false, nil
	}
	if err = tx.Commit(); err != nil {
		return peer.Relationship{}, nil, false, err
	}
	return current, currentDescription, true, nil
}

func (s *store) LoadPeerRelationship(ctx context.Context, dollID string, id peer.ID) (peer.Relationship, *peer.RelationshipDescription, error) {
	var relationshipJSON []byte
	var descriptionJSON []byte
	var stateRevision uint64
	if err := s.db.QueryRowContext(ctx, `SELECT relationship_json,description_json,state_revision FROM peer_relationships WHERE doll_id=? AND peer_id=?`, dollID, id).Scan(&relationshipJSON, &descriptionJSON, &stateRevision); errors.Is(err, sql.ErrNoRows) {
		return peer.Relationship{}, nil, peer.ErrRelationshipNotFound
	} else if err != nil {
		return peer.Relationship{}, nil, err
	}
	relationship, description, err := decodeRelationship(relationshipJSON, descriptionJSON)
	if err == nil {
		relationship.StateRevision = stateRevision
	}
	return relationship, description, err
}

func decodeRelationship(relationshipJSON, descriptionJSON []byte) (peer.Relationship, *peer.RelationshipDescription, error) {
	var relationship peer.Relationship
	if err := json.Unmarshal(relationshipJSON, &relationship); err != nil {
		return peer.Relationship{}, nil, err
	}
	if len(descriptionJSON) == 0 {
		return relationship, nil, nil
	}
	var description peer.RelationshipDescription
	if err := json.Unmarshal(descriptionJSON, &description); err != nil || description.Validate() != nil {
		return peer.Relationship{}, nil, fmt.Errorf("peer persistence: corrupt relationship description")
	}
	return relationship, &description, nil
}

func (s *store) ListPeerRelationships(ctx context.Context, dollID string, query peer.RelationshipQuery) ([]peer.RelationshipSummary, error) {
	pattern := "%" + strings.ToLower(strings.TrimSpace(query.Text)) + "%"
	rows, err := s.db.QueryContext(ctx, `SELECT r.relationship_json,r.description_revision,r.state_revision,
		substr(COALESCE((SELECT MIN(json_extract(b.binding_json,'$.claim.display_name')) FROM peer_bindings b
		WHERE b.doll_id=r.doll_id AND b.peer_id=r.peer_id AND trim(COALESCE(json_extract(b.binding_json,'$.claim.display_name'),''))<>''),''),1,?)
		FROM peer_relationships r WHERE r.doll_id=? AND (? OR r.ended_at IS NULL) AND
		(?='' OR lower(r.peer_id) LIKE ? OR EXISTS (SELECT 1 FROM peer_bindings b WHERE b.doll_id=r.doll_id AND b.peer_id=r.peer_id AND lower(COALESCE(json_extract(b.binding_json,'$.claim.display_name'),'')) LIKE ?))
		ORDER BY r.peer_id LIMIT ? OFFSET ?`, peer.MaxRelationshipDisplayLabelRunes, dollID, query.IncludeEnded, strings.TrimSpace(query.Text), pattern, pattern, query.Limit, query.Offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []peer.RelationshipSummary
	for rows.Next() {
		var data []byte
		var descriptionRevision uint64
		var stateRevision uint64
		var displayLabel string
		var value peer.Relationship
		if err := rows.Scan(&data, &descriptionRevision, &stateRevision, &displayLabel); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(data, &value); err != nil {
			return nil, err
		}
		value.StateRevision = stateRevision
		result = append(result, peer.RelationshipSummary{Relationship: value, DisplayLabel: displayLabel, DescriptionRevision: descriptionRevision})
	}
	return result, rows.Err()
}

func (s *store) ReplacePeerRelationshipDescription(ctx context.Context, dollID string, id peer.ID, expected uint64, next peer.RelationshipDescription) (peer.Relationship, peer.RelationshipDescription, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return peer.Relationship{}, peer.RelationshipDescription{}, false, err
	}
	defer tx.Rollback()
	var relationshipJSON []byte
	var descriptionRevision, stateRevision uint64
	if err = tx.QueryRowContext(ctx, `SELECT relationship_json,description_revision,state_revision FROM peer_relationships WHERE doll_id=? AND peer_id=? AND ended_at IS NULL`, dollID, id).Scan(&relationshipJSON, &descriptionRevision, &stateRevision); errors.Is(err, sql.ErrNoRows) {
		return peer.Relationship{}, peer.RelationshipDescription{}, false, peer.ErrRelationshipNotFound
	} else if err != nil {
		return peer.Relationship{}, peer.RelationshipDescription{}, false, err
	}
	if stateRevision != expected {
		return peer.Relationship{}, peer.RelationshipDescription{}, false, nil
	}
	var relationship peer.Relationship
	if err = json.Unmarshal(relationshipJSON, &relationship); err != nil {
		return peer.Relationship{}, peer.RelationshipDescription{}, false, err
	}
	relationship.StateRevision = stateRevision + 1
	next.Revision = descriptionRevision + 1
	relationshipJSON, _ = json.Marshal(relationship)
	data, _ := json.Marshal(next)
	result, err := tx.ExecContext(ctx, `UPDATE peer_relationships SET relationship_json=?,description_json=?,description_revision=?,state_revision=? WHERE doll_id=? AND peer_id=? AND ended_at IS NULL AND state_revision=?`, relationshipJSON, data, next.Revision, relationship.StateRevision, dollID, id, expected)
	if err != nil {
		return peer.Relationship{}, peer.RelationshipDescription{}, false, err
	}
	changed, _ := result.RowsAffected()
	if changed != 1 {
		return peer.Relationship{}, peer.RelationshipDescription{}, false, nil
	}
	if err = tx.Commit(); err != nil {
		return peer.Relationship{}, peer.RelationshipDescription{}, false, err
	}
	return relationship, next, true, nil
}

func (s *store) EndPeerRelationship(ctx context.Context, dollID string, id peer.ID, expected uint64, at time.Time) (peer.Relationship, bool, error) {
	write, err := s.beginImmediatePeerWrite(ctx)
	if err != nil {
		return peer.Relationship{}, false, err
	}
	defer write.rollback(context.Background())
	var primaryID string
	if stateErr := write.conn.QueryRowContext(ctx, `SELECT COALESCE(json_extract(state_json,'$.peer_id'),'') FROM peer_primary_state WHERE doll_id=?`, dollID).Scan(&primaryID); stateErr != nil && !errors.Is(stateErr, sql.ErrNoRows) {
		return peer.Relationship{}, false, stateErr
	}
	if peer.ID(primaryID) == id {
		return peer.Relationship{}, false, peer.ErrPrimaryRelationship
	}
	var data []byte
	var stateRevision uint64
	if err = write.conn.QueryRowContext(ctx, `SELECT relationship_json,state_revision FROM peer_relationships WHERE doll_id=? AND peer_id=? AND ended_at IS NULL`, dollID, id).Scan(&data, &stateRevision); errors.Is(err, sql.ErrNoRows) {
		return peer.Relationship{}, false, peer.ErrRelationshipNotFound
	} else if err != nil {
		return peer.Relationship{}, false, err
	}
	if stateRevision != expected {
		return peer.Relationship{}, false, nil
	}
	var relationship peer.Relationship
	if err = json.Unmarshal(data, &relationship); err != nil {
		return peer.Relationship{}, false, err
	}
	relationship.EndedAt = &at
	relationship.StateRevision = stateRevision + 1
	data, _ = json.Marshal(relationship)
	result, err := write.conn.ExecContext(ctx, `UPDATE peer_relationships SET relationship_json=?,state_revision=?,ended_at=? WHERE doll_id=? AND peer_id=? AND ended_at IS NULL AND state_revision=?`, data, relationship.StateRevision, at.Format(time.RFC3339Nano), dollID, id, expected)
	if err != nil {
		return peer.Relationship{}, false, err
	}
	changed, _ := result.RowsAffected()
	if changed != 1 {
		return peer.Relationship{}, false, nil
	}
	if err = write.commit(ctx); err != nil {
		return peer.Relationship{}, false, err
	}
	return relationship, true, nil
}
