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
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	identityJSON, _ := json.Marshal(identity)
	if _, err = tx.ExecContext(ctx, `INSERT INTO peer_identities(doll_id,peer_id,identity_json) VALUES(?,?,?)`, dollID, identity.ID, identityJSON); err != nil {
		return mapPeerWriteError(err)
	}
	if err = insertPeerBinding(ctx, tx, dollID, binding); err != nil {
		return err
	}
	if err = insertPeerRelationship(ctx, tx, dollID, relationship, description); err != nil {
		return err
	}
	return tx.Commit()
}

func insertPeerRelationship(ctx context.Context, tx *sql.Tx, dollID string, relationship peer.Relationship, description *peer.RelationshipDescription) error {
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
	_, err = tx.ExecContext(ctx, `INSERT INTO peer_relationships(doll_id,peer_id,relationship_json,description_json,description_revision,ended_at) VALUES(?,?,?,?,?,NULL)`, dollID, relationship.PeerID, relationshipJSON, descriptionJSON, revision)
	return mapPeerWriteError(err)
}

func (s *store) EstablishPeerRelationship(ctx context.Context, dollID string, relationship peer.Relationship, description *peer.RelationshipDescription) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var ended sql.NullString
	err = tx.QueryRowContext(ctx, `SELECT ended_at FROM peer_relationships WHERE doll_id=? AND peer_id=?`, dollID, relationship.PeerID).Scan(&ended)
	if errors.Is(err, sql.ErrNoRows) {
		if err = insertPeerRelationship(ctx, tx, dollID, relationship, description); err != nil {
			return err
		}
	} else if err != nil {
		return err
	} else if !ended.Valid {
		return peer.ErrBindingConflict
	} else {
		relationshipJSON, _ := json.Marshal(relationship)
		var result sql.Result
		if description == nil {
			result, err = tx.ExecContext(ctx, `UPDATE peer_relationships SET relationship_json=?,ended_at=NULL WHERE doll_id=? AND peer_id=? AND ended_at IS NOT NULL`, relationshipJSON, dollID, relationship.PeerID)
		} else {
			descriptionJSON, _ := json.Marshal(description)
			result, err = tx.ExecContext(ctx, `UPDATE peer_relationships SET relationship_json=?,description_json=?,description_revision=?,ended_at=NULL WHERE doll_id=? AND peer_id=? AND ended_at IS NOT NULL`, relationshipJSON, descriptionJSON, description.Revision, dollID, relationship.PeerID)
		}
		if err != nil {
			return err
		}
		if changed, _ := result.RowsAffected(); changed != 1 {
			return peer.ErrBindingConflict
		}
	}
	return tx.Commit()
}

func (s *store) LoadPeerRelationship(ctx context.Context, dollID string, id peer.ID) (peer.Relationship, *peer.RelationshipDescription, error) {
	var relationshipJSON []byte
	var descriptionJSON []byte
	if err := s.db.QueryRowContext(ctx, `SELECT relationship_json,description_json FROM peer_relationships WHERE doll_id=? AND peer_id=?`, dollID, id).Scan(&relationshipJSON, &descriptionJSON); errors.Is(err, sql.ErrNoRows) {
		return peer.Relationship{}, nil, peer.ErrRelationshipNotFound
	} else if err != nil {
		return peer.Relationship{}, nil, err
	}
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

func (s *store) ListPeerRelationships(ctx context.Context, dollID string, offset, limit int) ([]peer.Relationship, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT relationship_json FROM peer_relationships WHERE doll_id=? AND ended_at IS NULL ORDER BY peer_id LIMIT ? OFFSET ?`, dollID, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []peer.Relationship
	for rows.Next() {
		var data []byte
		var value peer.Relationship
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(data, &value); err != nil {
			return nil, err
		}
		result = append(result, value)
	}
	return result, rows.Err()
}

func (s *store) ReplacePeerRelationshipDescription(ctx context.Context, dollID string, id peer.ID, expected uint64, next peer.RelationshipDescription) (bool, error) {
	data, err := json.Marshal(next)
	if err != nil {
		return false, err
	}
	result, err := s.db.ExecContext(ctx, `UPDATE peer_relationships SET description_json=?,description_revision=? WHERE doll_id=? AND peer_id=? AND ended_at IS NULL AND description_revision=?`, data, next.Revision, dollID, id, expected)
	if err != nil {
		return false, err
	}
	changed, err := result.RowsAffected()
	return changed == 1, err
}

func (s *store) EndPeerRelationship(ctx context.Context, dollID string, id peer.ID, expected uint64, at time.Time) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var data []byte
	var revision uint64
	if err = tx.QueryRowContext(ctx, `SELECT relationship_json,description_revision FROM peer_relationships WHERE doll_id=? AND peer_id=? AND ended_at IS NULL`, dollID, id).Scan(&data, &revision); errors.Is(err, sql.ErrNoRows) {
		return false, peer.ErrRelationshipNotFound
	} else if err != nil {
		return false, err
	}
	if revision != expected {
		return false, nil
	}
	var relationship peer.Relationship
	if err = json.Unmarshal(data, &relationship); err != nil {
		return false, err
	}
	relationship.EndedAt = &at
	data, _ = json.Marshal(relationship)
	result, err := tx.ExecContext(ctx, `UPDATE peer_relationships SET relationship_json=?,ended_at=? WHERE doll_id=? AND peer_id=? AND ended_at IS NULL AND description_revision=?`, data, at.Format(time.RFC3339Nano), dollID, id, expected)
	if err != nil {
		return false, err
	}
	changed, _ := result.RowsAffected()
	if changed != 1 {
		return false, nil
	}
	return true, tx.Commit()
}
