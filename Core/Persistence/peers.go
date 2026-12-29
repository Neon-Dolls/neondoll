package persistence

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Neon-Dolls/neondoll/Core/Peer"
)

func (s *store) CreatePeerIdentity(ctx context.Context, dollID string, identity peer.Identity) error {
	return s.createPeerIdentity(ctx, dollID, identity, nil)
}

func (s *store) CreatePeerIdentityWithBinding(ctx context.Context, dollID string, identity peer.Identity, binding peer.Binding) error {
	return s.createPeerIdentity(ctx, dollID, identity, &binding)
}

func (s *store) createPeerIdentity(ctx context.Context, dollID string, identity peer.Identity, binding *peer.Binding) error {
	if strings.TrimSpace(dollID) == "" || identity.Validate() != nil || binding != nil && (binding.Validate() != nil || binding.PeerID != identity.ID) {
		return peer.ErrInvalidIdentity
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	data, err := json.Marshal(identity)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO peer_identities(doll_id, peer_id, identity_json) VALUES(?,?,?)`, dollID, identity.ID, data); err != nil {
		return mapPeerWriteError(err)
	}
	if binding != nil {
		if err = insertPeerBinding(ctx, tx, dollID, *binding); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *store) LoadPeerIdentity(ctx context.Context, dollID string, id peer.ID) (peer.Identity, error) {
	var data []byte
	if err := s.db.QueryRowContext(ctx, `SELECT identity_json FROM peer_identities WHERE doll_id=? AND peer_id=?`, dollID, id).Scan(&data); errors.Is(err, sql.ErrNoRows) {
		return peer.Identity{}, peer.ErrIdentityNotFound
	} else if err != nil {
		return peer.Identity{}, err
	}
	var value peer.Identity
	if err := json.Unmarshal(data, &value); err != nil || value.Validate() != nil {
		return peer.Identity{}, fmt.Errorf("peer persistence: corrupt identity")
	}
	return value, nil
}

func (s *store) ListPeerIdentities(ctx context.Context, dollID string) ([]peer.Identity, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT identity_json FROM peer_identities WHERE doll_id=? ORDER BY peer_id`, dollID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []peer.Identity
	for rows.Next() {
		var data []byte
		var value peer.Identity
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(data, &value); err != nil || value.Validate() != nil {
			return nil, fmt.Errorf("peer persistence: corrupt identity")
		}
		result = append(result, value)
	}
	return result, rows.Err()
}

func (s *store) CreatePeerBinding(ctx context.Context, dollID string, binding peer.Binding) error {
	if binding.Validate() != nil || strings.TrimSpace(dollID) == "" {
		return peer.ErrInvalidIdentity
	}
	write, err := s.beginImmediatePeerWrite(ctx)
	if err != nil {
		return err
	}
	defer write.rollback(context.Background())
	if err = insertPeerBinding(ctx, write.conn, dollID, binding); err != nil {
		return err
	}
	return write.commit(ctx)
}

type peerSQLExecutor interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func insertPeerBinding(ctx context.Context, tx peerSQLExecutor, dollID string, binding peer.Binding) error {
	data, err := json.Marshal(binding)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO peer_bindings(doll_id,binding_id,peer_id,gateway_instance,transport,account_namespace,account_subject,binding_json,revoked_at) VALUES(?,?,?,?,?,?,?,?,NULL)`,
		dollID, binding.BindingID, binding.PeerID, binding.Evidence.GatewayInstance, binding.Evidence.Transport, binding.Evidence.AccountNamespace, binding.Evidence.AccountSubject, data)
	return mapPeerWriteError(err)
}

func (s *store) LoadPeerBinding(ctx context.Context, dollID, bindingID string) (peer.Binding, error) {
	return scanPeerBinding(s.db.QueryRowContext(ctx, `SELECT binding_json, revoked_at FROM peer_bindings WHERE doll_id=? AND binding_id=?`, dollID, bindingID))
}

func (s *store) ListPeerBindings(ctx context.Context, dollID string, id peer.ID) ([]peer.Binding, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT binding_json, revoked_at FROM peer_bindings WHERE doll_id=? AND peer_id=? ORDER BY binding_id`, dollID, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []peer.Binding
	for rows.Next() {
		value, err := scanPeerBinding(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, value)
	}
	return result, rows.Err()
}

func (s *store) ResolvePeerBinding(ctx context.Context, dollID string, evidence peer.TransportEvidence) (peer.Binding, error) {
	return scanPeerBinding(s.db.QueryRowContext(ctx, `SELECT binding_json, revoked_at FROM peer_bindings WHERE doll_id=? AND gateway_instance=? AND transport=? AND account_namespace=? AND account_subject=? AND revoked_at IS NULL`,
		dollID, evidence.GatewayInstance, evidence.Transport, evidence.AccountNamespace, evidence.AccountSubject))
}

func (s *store) LoadPeerBindingAssociation(ctx context.Context, dollID string, evidence peer.TransportEvidence) (peer.Binding, error) {
	return scanPeerBinding(s.db.QueryRowContext(ctx, `SELECT binding_json, revoked_at FROM peer_bindings WHERE doll_id=? AND gateway_instance=? AND transport=? AND account_namespace=? AND account_subject=?`,
		dollID, evidence.GatewayInstance, evidence.Transport, evidence.AccountNamespace, evidence.AccountSubject))
}

type peerRowScanner interface{ Scan(...any) error }

func scanPeerBinding(row peerRowScanner) (peer.Binding, error) {
	var data []byte
	var revoked sql.NullString
	if err := row.Scan(&data, &revoked); errors.Is(err, sql.ErrNoRows) {
		return peer.Binding{}, peer.ErrIdentityNotFound
	} else if err != nil {
		return peer.Binding{}, err
	}
	var value peer.Binding
	if err := json.Unmarshal(data, &value); err != nil {
		return peer.Binding{}, fmt.Errorf("peer persistence: corrupt binding")
	}
	if revoked.Valid {
		at, err := time.Parse(time.RFC3339Nano, revoked.String)
		if err != nil {
			return peer.Binding{}, err
		}
		value.RevokedAt = &at
	}
	if value.Validate() != nil {
		return peer.Binding{}, fmt.Errorf("peer persistence: corrupt binding")
	}
	return value, nil
}

func (s *store) RevokePeerBinding(ctx context.Context, dollID, bindingID string, at time.Time) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	value, err := scanPeerBinding(tx.QueryRowContext(ctx, `SELECT binding_json, revoked_at FROM peer_bindings WHERE doll_id=? AND binding_id=?`, dollID, bindingID))
	if err != nil {
		return false, err
	}
	if value.RevokedAt != nil {
		return false, peer.ErrBindingConflict
	}
	value.RevokedAt = &at
	data, err := json.Marshal(value)
	if err != nil {
		return false, err
	}
	result, err := tx.ExecContext(ctx, `UPDATE peer_bindings SET binding_json=?, revoked_at=? WHERE doll_id=? AND binding_id=? AND revoked_at IS NULL`, data, at.Format(time.RFC3339Nano), dollID, bindingID)
	if err != nil {
		return false, err
	}
	changed, _ := result.RowsAffected()
	if changed != 1 {
		return false, peer.ErrBindingConflict
	}
	return true, tx.Commit()
}

func (s *store) RecordPeerEvidence(ctx context.Context, dollID string, evidence peer.TransportEvidence) (peer.TransportEvidence, error) {
	return s.recordPeerEvidence(ctx, dollID, evidence, "")
}

func (s *store) RecordRecoveryEvidence(ctx context.Context, dollID string, evidence peer.TransportEvidence, updateID string) (peer.TransportEvidence, error) {
	if updateID == "" {
		return peer.TransportEvidence{}, peer.ErrInvalidIdentity
	}
	return s.recordPeerEvidence(ctx, dollID, evidence, updateID)
}

func (s *store) recordPeerEvidence(ctx context.Context, dollID string, evidence peer.TransportEvidence, updateID string) (peer.TransportEvidence, error) {
	data, err := json.Marshal(evidence)
	if err != nil {
		return peer.TransportEvidence{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return peer.TransportEvidence{}, err
	}
	defer tx.Rollback()
	if updateID != "" {
		result, err := tx.ExecContext(ctx, `INSERT INTO dollcard_recovery_updates(doll_id,gateway,update_id,evidence_id)
			SELECT ?,?,?,? WHERE EXISTS (SELECT 1 FROM dollcard_full_migrations WHERE doll_id=? AND status=?)
			ON CONFLICT(doll_id,gateway,update_id) DO NOTHING`, dollID, evidence.GatewayInstance, updateID, evidence.EvidenceID, dollID, MigrationAwaitingRecovery)
		if err != nil {
			return peer.TransportEvidence{}, err
		}
		count, err := result.RowsAffected()
		if err != nil || count == 0 {
			return peer.TransportEvidence{}, err
		}
	}
	result, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO peer_evidence(doll_id,evidence_id,evidence_json) VALUES(?,?,?)`, dollID, evidence.EvidenceID, data)
	if err != nil {
		return peer.TransportEvidence{}, err
	}
	inserted, err := result.RowsAffected()
	if err != nil {
		return peer.TransportEvidence{}, err
	}
	if inserted == 0 {
		var existingData []byte
		if err := tx.QueryRowContext(ctx, `SELECT evidence_json FROM peer_evidence WHERE doll_id=? AND evidence_id=?`, dollID, evidence.EvidenceID).Scan(&existingData); err != nil {
			return peer.TransportEvidence{}, err
		}
		var existing peer.TransportEvidence
		if err := json.Unmarshal(existingData, &existing); err != nil {
			return peer.TransportEvidence{}, err
		}
		if existing.GatewayInstance != evidence.GatewayInstance || existing.Transport != evidence.Transport || existing.AccountNamespace != evidence.AccountNamespace || existing.AccountSubject != evidence.AccountSubject || existing.DeviceID != evidence.DeviceID || existing.Method != evidence.Method {
			return peer.TransportEvidence{}, peer.ErrBindingConflict
		}
		if evidence.AuthenticatedAt.After(existing.AuthenticatedAt) {
			if _, err := tx.ExecContext(ctx, `UPDATE peer_evidence SET evidence_json=?, observed_at=? WHERE doll_id=? AND evidence_id=?`, data, evidence.AuthenticatedAt.Format(time.RFC3339Nano), dollID, evidence.EvidenceID); err != nil {
				return peer.TransportEvidence{}, err
			}
			existing = evidence
		}
		evidence = existing
	}
	if err := tx.Commit(); err != nil {
		return peer.TransportEvidence{}, err
	}
	return evidence, nil
}

func (s *store) LoadPeerEvidence(ctx context.Context, dollID, evidenceID string) (peer.TransportEvidence, error) {
	var data []byte
	if err := s.db.QueryRowContext(ctx, `SELECT evidence_json FROM peer_evidence WHERE doll_id=? AND evidence_id=?`, dollID, evidenceID).Scan(&data); errors.Is(err, sql.ErrNoRows) {
		return peer.TransportEvidence{}, peer.ErrIdentityNotFound
	} else if err != nil {
		return peer.TransportEvidence{}, err
	}
	var value peer.TransportEvidence
	if err := json.Unmarshal(data, &value); err != nil {
		return peer.TransportEvidence{}, err
	}
	return value, nil
}

func (s *store) ListPeerEvidence(ctx context.Context, dollID string) ([]peer.TransportEvidence, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT evidence_json FROM peer_evidence WHERE doll_id=? ORDER BY evidence_id`, dollID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []peer.TransportEvidence
	for rows.Next() {
		var data []byte
		var value peer.TransportEvidence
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

func mapPeerWriteError(err error) error {
	if err == nil {
		return nil
	}
	if strings.Contains(err.Error(), "UNIQUE constraint failed") || strings.Contains(err.Error(), "FOREIGN KEY constraint failed") {
		return fmt.Errorf("%w: %v", peer.ErrBindingConflict, err)
	}
	return err
}
