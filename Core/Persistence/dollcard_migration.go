package persistence

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"time"

	peer "github.com/Neon-Dolls/neondoll/Core/Peer"
)

// ListFreshRecoveryEvidence reads only observations recorded during recovery.
func ListFreshRecoveryEvidence(ctx context.Context, path, dollID string, now time.Time) ([]peer.TransportEvidence, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	dsn := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro"}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, err
	}
	defer db.Close()
	rows, err := db.QueryContext(ctx, `SELECT e.evidence_json FROM peer_evidence e
		JOIN dollcard_full_migrations m ON m.doll_id=e.doll_id
		WHERE e.doll_id=? AND m.status=? AND EXISTS (
			SELECT 1 FROM dollcard_recovery_updates u WHERE u.doll_id=e.doll_id AND u.evidence_id=e.evidence_id)
		ORDER BY e.evidence_id`, dollID, MigrationAwaitingRecovery)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []peer.TransportEvidence{}
	for rows.Next() {
		var data []byte
		var evidence peer.TransportEvidence
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(data, &evidence); err != nil {
			return nil, err
		}
		if evidence.Method == peer.EvidenceMethodGatewayAccount && !evidence.AuthenticatedAt.After(now) &&
			evidence.FreshUntil != nil && evidence.FreshUntil.After(now) {
			result = append(result, evidence)
		}
	}
	return result, rows.Err()
}

type DollCardMigrationStatus string

const (
	MigrationRestoring        DollCardMigrationStatus = "restoring"
	MigrationAwaitingRecovery DollCardMigrationStatus = "awaiting_recovery"
	MigrationActive           DollCardMigrationStatus = "active"
)

type DollCardMigration struct {
	DollID    string                  `json:"doll_id"`
	RestoreID string                  `json:"restore_id"`
	Status    DollCardMigrationStatus `json:"status"`
	Stages    map[string]bool         `json:"stages"`
	Recovery  *peer.MigrationRecovery `json:"recovery,omitempty"`
	Report    json.RawMessage         `json:"report,omitempty"`
	UpdatedAt time.Time               `json:"updated_at"`
}

func (s *store) BeginFullDollCardMigration(ctx context.Context, dollID, restoreID string, recovery *peer.MigrationRecovery) (DollCardMigration, error) {
	if dollID == "" || restoreID == "" || (recovery != nil && (recovery.Validate() != nil || recovery.DollID != dollID)) {
		return DollCardMigration{}, ErrCannotSave
	}
	w, err := s.beginImmediatePeerWrite(ctx)
	if err != nil {
		return DollCardMigration{}, err
	}
	defer w.rollback(context.Background())
	current, err := loadFullMigrationConn(ctx, w.conn, dollID)
	if err == nil {
		if current.RestoreID != restoreID {
			return DollCardMigration{}, ErrRestoreConflict
		}
		if err = w.commit(ctx); err != nil {
			return DollCardMigration{}, err
		}
		return current, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return DollCardMigration{}, err
	}
	// Migration initialization and destination conflict detection share the
	// same IMMEDIATE transaction. A rejected restore therefore cannot publish a
	// gate that blocks an already-existing Doll.
	var existing string
	if err = w.conn.QueryRowContext(ctx, `SELECT doll_id FROM dolls LIMIT 1`).Scan(&existing); err == nil {
		return DollCardMigration{}, ErrRestoreConflict
	} else if !errors.Is(err, sql.ErrNoRows) {
		return DollCardMigration{}, err
	}
	stages, _ := json.Marshal(map[string]bool{})
	var recoveryJSON any
	if recovery != nil {
		recoveryJSON, _ = json.Marshal(recovery)
	}
	now := time.Now().UTC()
	if _, err = w.conn.ExecContext(ctx, `INSERT INTO dollcard_full_migrations(doll_id,restore_id,status,stages_json,recovery_json,updated_at) VALUES(?,?,?, ?,?,?)`, dollID, restoreID, MigrationRestoring, stages, recoveryJSON, now.Format(time.RFC3339Nano)); err != nil {
		return DollCardMigration{}, err
	}
	if err = w.commit(ctx); err != nil {
		return DollCardMigration{}, err
	}
	return DollCardMigration{DollID: dollID, RestoreID: restoreID, Status: MigrationRestoring, Stages: map[string]bool{}, Recovery: recovery, UpdatedAt: now}, nil
}

func (s *store) CommitFullDollCardMigrationStage(ctx context.Context, dollID, restoreID, stage string) error {
	w, err := s.beginImmediatePeerWrite(ctx)
	if err != nil {
		return err
	}
	defer w.rollback(context.Background())
	current, err := loadFullMigrationConn(ctx, w.conn, dollID)
	if err != nil || current.RestoreID != restoreID || current.Status != MigrationRestoring {
		if err != nil {
			return err
		}
		return ErrRestoreConflict
	}
	current.Stages[stage] = true
	stages, _ := json.Marshal(current.Stages)
	if _, err = w.conn.ExecContext(ctx, `UPDATE dollcard_full_migrations SET stages_json=?,updated_at=? WHERE doll_id=? AND restore_id=? AND status=?`, stages, time.Now().UTC().Format(time.RFC3339Nano), dollID, restoreID, MigrationRestoring); err != nil {
		return err
	}
	return w.commit(ctx)
}

func (s *store) CompleteFullDollCardMigration(ctx context.Context, dollID, restoreID string, required []string, report []byte) (DollCardMigrationStatus, error) {
	if !json.Valid(report) {
		return "", ErrCannotSave
	}
	w, err := s.beginImmediatePeerWrite(ctx)
	if err != nil {
		return "", err
	}
	defer w.rollback(context.Background())
	current, err := loadFullMigrationConn(ctx, w.conn, dollID)
	if err != nil || current.RestoreID != restoreID {
		if err != nil {
			return "", err
		}
		return "", ErrRestoreConflict
	}
	if current.Status == MigrationActive || current.Status == MigrationAwaitingRecovery {
		if err = w.commit(ctx); err != nil {
			return "", err
		}
		return current.Status, nil
	}
	if current.Status != MigrationRestoring {
		return "", ErrRestoreConflict
	}
	for _, stage := range required {
		if !current.Stages[stage] {
			return "", ErrRestoreConflict
		}
	}
	status := MigrationActive
	if current.Recovery != nil {
		status = MigrationAwaitingRecovery
	}
	if _, err = w.conn.ExecContext(ctx, `UPDATE dollcard_full_migrations SET status=?,report_json=?,updated_at=? WHERE doll_id=? AND restore_id=?`, status, report, time.Now().UTC().Format(time.RFC3339Nano), dollID, restoreID); err != nil {
		return "", err
	}
	if err = w.commit(ctx); err != nil {
		return "", err
	}
	return status, nil
}

func (s *store) LoadFullDollCardMigration(ctx context.Context, dollID string) (DollCardMigration, error) {
	return loadFullMigrationDB(ctx, s.db, dollID)
}

type migrationQuery interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func loadFullMigrationDB(ctx context.Context, q migrationQuery, dollID string) (DollCardMigration, error) {
	return loadMigration(ctx, q, dollID)
}
func loadFullMigrationConn(ctx context.Context, q migrationQuery, dollID string) (DollCardMigration, error) {
	return loadMigration(ctx, q, dollID)
}
func loadMigration(ctx context.Context, q migrationQuery, dollID string) (DollCardMigration, error) {
	var result DollCardMigration
	var stages, recovery, report []byte
	var updated string
	err := q.QueryRowContext(ctx, `SELECT doll_id,restore_id,status,stages_json,recovery_json,report_json,updated_at FROM dollcard_full_migrations WHERE doll_id=?`, dollID).Scan(&result.DollID, &result.RestoreID, &result.Status, &stages, &recovery, &report, &updated)
	if err != nil {
		return result, err
	}
	if json.Unmarshal(stages, &result.Stages) != nil {
		return result, ErrCannotDecode
	}
	if len(recovery) > 0 && string(recovery) != "null" {
		result.Recovery = &peer.MigrationRecovery{}
		if json.Unmarshal(recovery, result.Recovery) != nil || result.Recovery.Validate() != nil {
			return result, ErrCannotDecode
		}
	}
	if len(report) > 0 && string(report) != "{}" {
		result.Report = append([]byte(nil), report...)
	}
	result.UpdatedAt, err = time.Parse(time.RFC3339Nano, updated)
	return result, err
}

func (s *store) ConsumeDollCardExportAuthorization(ctx context.Context, dollID string, primary peer.ID, auth peer.CredentialAuthorization, at time.Time) error {
	w, err := s.beginImmediatePeerWrite(ctx)
	if err != nil {
		return err
	}
	defer w.rollback(context.Background())
	var stateJSON []byte
	if err = w.conn.QueryRowContext(ctx, `SELECT state_json FROM peer_primary_state WHERE doll_id=?`, dollID).Scan(&stateJSON); err != nil {
		return err
	}
	var state peer.PrimaryState
	if json.Unmarshal(stateJSON, &state) != nil || state.PeerID != primary {
		return peer.ErrStalePrimary
	}
	if err = consumeCredentialProof(ctx, w.conn, dollID, primary, auth, at, "dollcard.export"); err != nil {
		return err
	}
	return w.commit(ctx)
}

func (s *store) CompleteDollCardPrimaryRecovery(ctx context.Context, dollID string, artifact peer.MigrationRecoveryArtifact, proof string, binding peer.Binding, credential peer.PeerCredential, at time.Time) error {
	w, err := s.beginImmediatePeerWrite(ctx)
	if err != nil {
		return err
	}
	defer w.rollback(context.Background())
	current, err := loadFullMigrationConn(ctx, w.conn, dollID)
	if err != nil || current.Status != MigrationAwaitingRecovery || current.Recovery == nil || !artifact.Verify(*current.Recovery, current.RestoreID, proof) {
		return peer.ErrInvalidCredential
	}
	if artifact.PrimaryPeerID != binding.PeerID || credential.PeerID != binding.PeerID {
		return peer.ErrInvalidCredential
	}
	var stateJSON []byte
	if err = w.conn.QueryRowContext(ctx, `SELECT state_json FROM peer_primary_state WHERE doll_id=?`, dollID).Scan(&stateJSON); err != nil {
		return err
	}
	var primary peer.PrimaryState
	if json.Unmarshal(stateJSON, &primary) != nil || primary.PeerID != artifact.PrimaryPeerID {
		return peer.ErrStalePrimary
	}
	var evidenceJSON []byte
	if err = w.conn.QueryRowContext(ctx, `SELECT evidence_json FROM peer_evidence WHERE doll_id=? AND evidence_id=?`, dollID, binding.Evidence.EvidenceID).Scan(&evidenceJSON); err != nil {
		return peer.ErrInsufficientAssurance
	}
	var observed peer.TransportEvidence
	if json.Unmarshal(evidenceJSON, &observed) != nil || !observed.AuthenticatedAt.Equal(binding.Evidence.AuthenticatedAt) || observed.FreshUntil == nil || !observed.FreshUntil.After(at) ||
		observed.GatewayInstance != binding.Evidence.GatewayInstance || observed.Transport != binding.Evidence.Transport || observed.AccountNamespace != binding.Evidence.AccountNamespace || observed.AccountSubject != binding.Evidence.AccountSubject {
		return peer.ErrInsufficientAssurance
	}
	bindingJSON, _ := json.Marshal(binding)
	_, err = w.conn.ExecContext(ctx, `INSERT INTO peer_bindings(doll_id,binding_id,peer_id,gateway_instance,transport,account_namespace,account_subject,binding_json) VALUES(?,?,?,?,?,?,?,?)`, dollID, binding.BindingID, binding.PeerID, binding.Evidence.GatewayInstance, binding.Evidence.Transport, binding.Claim.Namespace, binding.Claim.Subject, bindingJSON)
	if err != nil {
		return mapPeerWriteError(err)
	}
	_, err = w.conn.ExecContext(ctx, `INSERT INTO peer_credentials(doll_id,credential_id,peer_id,method,secret,created_at,last_totp_step,fingerprint) VALUES(?,?,?,?,?,?,0,?)`, dollID, credential.CredentialID, credential.PeerID, credential.Method, credential.Secret, credential.CreatedAt.UTC().Format(time.RFC3339Nano), credential.Fingerprint)
	if err != nil {
		return err
	}
	result, err := w.conn.ExecContext(ctx, `UPDATE dollcard_full_migrations SET status=?,recovery_consumed_at=?,updated_at=? WHERE doll_id=? AND status=? AND recovery_consumed_at IS NULL`, MigrationActive, at.Format(time.RFC3339Nano), at.Format(time.RFC3339Nano), dollID, MigrationAwaitingRecovery)
	if err != nil {
		return err
	}
	rows, _ := result.RowsAffected()
	if rows != 1 {
		return peer.ErrCredentialReplay
	}
	return w.commit(ctx)
}

func (s *store) RequireDollOperational(ctx context.Context, dollID string) error {
	current, err := s.LoadFullDollCardMigration(ctx, dollID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("%w: migration state: %v", ErrCannotDecode, err)
	}
	if current.Status != MigrationActive {
		return fmt.Errorf("%w: DollCard migration is %s", ErrRestoreConflict, current.Status)
	}
	return nil
}
