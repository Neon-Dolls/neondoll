package persistence

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	peer "github.com/Neon-Dolls/neondoll/Core/Peer"
	permissionrequest "github.com/Neon-Dolls/neondoll/Core/PermissionRequest"
	"github.com/Neon-Dolls/neondoll/DollState"

	_ "modernc.org/sqlite"
)

// Common errors returned by Store operations.
var (
	ErrDollNotFound    = errors.New("persistence: doll not found")
	ErrInvalidDollID   = errors.New("persistence: invalid doll ID")
	ErrCannotOpen      = errors.New("persistence: cannot open database")
	ErrCannotSave      = errors.New("persistence: cannot save doll")
	ErrCannotDecode    = errors.New("persistence: cannot decode stored state")
	ErrRestoreConflict = errors.New("persistence: DollCard restore conflicts with existing state")
)

// Store is the public interface for Doll persistence.
type Store interface {
	// SaveDoll stores or replaces a Doll's state keyed by its DollID.
	SaveDoll(ctx context.Context, state *dollstate.DollState) error

	// LoadDoll retrieves a Doll's state by its stable DollID.
	LoadDoll(ctx context.Context, dollID string) (*dollstate.DollState, error)

	// Close releases the underlying database connection.
	Close() error
}

// store is the SQLite implementation of Store.
type store struct {
	db          *sql.DB
	peerWriteMu sync.Mutex
}

// NewStore opens (or creates) a SQLite database at dbPath and returns a Store.
func NewStore(dbPath string) (Store, error) {
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %v", ErrCannotOpen, dbPath, err)
	}

	// Enable WAL mode and foreign keys for robustness.
	pragmas := []string{
		"PRAGMA journal_mode=WAL",
		"PRAGMA foreign_keys=ON",
		"PRAGMA busy_timeout=5000",
	}
	for _, p := range pragmas {
		if _, err := db.Exec(p); err != nil {
			db.Close()
			return nil, fmt.Errorf("%w: pragma %q: %v", ErrCannotOpen, p, err)
		}
	}

	if err := createSchema(db); err != nil {
		db.Close()
		return nil, fmt.Errorf("%w: schema: %v", ErrCannotOpen, err)
	}
	if dbPath != ":memory:" {
		if err := os.Chmod(dbPath, 0o600); err != nil {
			db.Close()
			return nil, fmt.Errorf("%w: protect database: %v", ErrCannotOpen, err)
		}
	}

	return &store{db: db}, nil
}

// columnExists checks whether a column exists in a table by querying
// PRAGMA table_info. Table names are interpolated via fmt.Sprintf because
// SQLite PRAGMAs do not support parameterized placeholders.
func columnExists(db *sql.DB, table, column string) (bool, error) {
	query := fmt.Sprintf("PRAGMA table_info('%s')", table)
	rows, err := db.Query(query)
	if err != nil {
		return false, fmt.Errorf("schema inspection: %s: %v", query, err)
	}
	defer rows.Close()

	for rows.Next() {
		var (
			cid        int
			name, ctyp string
			notnull    int
			dflt       sql.NullString
			pk         int
		)
		if err := rows.Scan(&cid, &name, &ctyp, &notnull, &dflt, &pk); err != nil {
			return false, fmt.Errorf("scan %s: %v", query, err)
		}
		if name == column {
			return true, nil
		}
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	return false, nil
}

// createSchema ensures the dolls and memories tables exist and migrates
// columns for Drive and Goal JSON persistence.
func createSchema(db *sql.DB) error {
	schema := `
	CREATE TABLE IF NOT EXISTS dolls (
		doll_id      TEXT PRIMARY KEY,
		version      INTEGER NOT NULL,
		identity_json TEXT NOT NULL,
		soul_json     TEXT NOT NULL,
		provenance_json TEXT NOT NULL DEFAULT '[]',
		created_at   TEXT NOT NULL DEFAULT (datetime('now')),
		updated_at   TEXT NOT NULL DEFAULT (datetime('now'))
	);
	CREATE TABLE IF NOT EXISTS memories (
		doll_id        TEXT NOT NULL,
		seq            INTEGER NOT NULL,
		mem_id         TEXT NOT NULL,
		interaction_id TEXT NOT NULL DEFAULT '',
		kind           TEXT NOT NULL,
		content        TEXT NOT NULL,
		timestamp      TEXT NOT NULL DEFAULT '',
		PRIMARY KEY (doll_id, seq),
		FOREIGN KEY (doll_id) REFERENCES dolls(doll_id)
	);
	CREATE TABLE IF NOT EXISTS dollcard_restores (
		doll_id TEXT PRIMARY KEY,
		restore_id TEXT NOT NULL,
		status TEXT NOT NULL CHECK(status IN ('pending','completed')),
		report_json TEXT NOT NULL DEFAULT '{}',
		created_at TEXT NOT NULL,
		updated_at TEXT NOT NULL,
		FOREIGN KEY (doll_id) REFERENCES dolls(doll_id)
	);`
	if _, err := db.Exec(schema); err != nil {
		return err
	}
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS dollcard_opaque_sections (
		doll_id TEXT NOT NULL, section_id TEXT NOT NULL, index_json BLOB NOT NULL,
		payloads_json BLOB NOT NULL, PRIMARY KEY(doll_id,section_id),
		FOREIGN KEY(doll_id) REFERENCES dolls(doll_id))`); err != nil {
		return fmt.Errorf("dollcard_opaque_sections table: %v", err)
	}
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS dollcard_full_migrations (
		doll_id TEXT PRIMARY KEY, restore_id TEXT NOT NULL, status TEXT NOT NULL,
		stages_json BLOB NOT NULL DEFAULT '{}', recovery_json BLOB, report_json BLOB NOT NULL DEFAULT '{}',
		recovery_consumed_at TEXT, updated_at TEXT NOT NULL)`); err != nil {
		return fmt.Errorf("dollcard_full_migrations table: %v", err)
	}
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS dollcard_recovery_updates (
		doll_id TEXT NOT NULL, gateway TEXT NOT NULL, update_id TEXT NOT NULL, evidence_id TEXT NOT NULL,
		PRIMARY KEY(doll_id,gateway,update_id))`); err != nil {
		return err
	}
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS dollcard_authority_resolutions (
		doll_id TEXT NOT NULL, record_id TEXT NOT NULL, resolution TEXT NOT NULL,
		resolution_decision_id TEXT, resolved_by TEXT NOT NULL, resolved_at TEXT NOT NULL,
		PRIMARY KEY(doll_id,record_id))`); err != nil {
		return fmt.Errorf("dollcard_authority_resolutions table: %v", err)
	}

	// Migrate JSON columns for Drives and Goals (Phase 2).
	// Use PRAGMA table_info to detect whether each column already exists
	// so we only run ALTER TABLE ADD COLUMN for genuinely missing columns.
	// Real ALTER failures on missing columns must bubble up.
	cols := []struct {
		name     string
		alterSQL string
	}{
		{"drives_json", "ALTER TABLE dolls ADD COLUMN drives_json TEXT NOT NULL DEFAULT '[]'"},
		{"goals_json", "ALTER TABLE dolls ADD COLUMN goals_json TEXT NOT NULL DEFAULT '[]'"},
		{"intentions_json", "ALTER TABLE dolls ADD COLUMN intentions_json TEXT NOT NULL DEFAULT '[]'"},
		{"self_json", "ALTER TABLE dolls ADD COLUMN self_json TEXT NOT NULL DEFAULT '{}'"},
		{"avatar_json", "ALTER TABLE dolls ADD COLUMN avatar_json TEXT NOT NULL DEFAULT '{}'"},
		{"preferences_json", "ALTER TABLE dolls ADD COLUMN preferences_json TEXT NOT NULL DEFAULT '{}'"},
		{"secrets_json", "ALTER TABLE dolls ADD COLUMN secrets_json TEXT NOT NULL DEFAULT '{}'"},
		{"auth_json", "ALTER TABLE dolls ADD COLUMN auth_json TEXT NOT NULL DEFAULT '{}'"},
		{"extensions_json", "ALTER TABLE dolls ADD COLUMN extensions_json TEXT NOT NULL DEFAULT '{}'"},
	}
	for _, c := range cols {
		exists, err := columnExists(db, "dolls", c.name)
		if err != nil {
			return fmt.Errorf("columnExists(%q): %v", c.name, err)
		}
		if !exists {
			if _, err := db.Exec(c.alterSQL); err != nil {
				return fmt.Errorf("migrate %s: %v", c.name, err)
			}
		}
	}
	if exists, err := columnExists(db, "dollcard_restores", "report_json"); err != nil {
		return fmt.Errorf("columnExists(%q): %v", "report_json", err)
	} else if !exists {
		if _, err := db.Exec(`ALTER TABLE dollcard_restores ADD COLUMN report_json TEXT NOT NULL DEFAULT '{}'`); err != nil {
			return fmt.Errorf("migrate report_json: %v", err)
		}
	}

	// M6: Pulse checkpoint table — Core-local runtime bookkeeping, NOT doll identity.
	_, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS pulse_checkpoints (
			doll_id         TEXT PRIMARY KEY,
			checkpoint_json TEXT NOT NULL,
			updated_at      TEXT NOT NULL DEFAULT (datetime('now'))
		);
	`)
	if err != nil {
		return fmt.Errorf("pulse_checkpoints table: %v", err)
	}

	// Core 6 M7.1: canonical, Doll-scoped Peer identities, verified external
	// bindings and Core-observed authentication evidence. These records are
	// independent of legacy Owner state and of the selected Memory Provider.
	_, err = db.Exec(`
		CREATE TABLE IF NOT EXISTS peer_identities (
			doll_id TEXT NOT NULL,
			peer_id TEXT NOT NULL,
			identity_json TEXT NOT NULL,
			created_at TEXT NOT NULL DEFAULT (datetime('now')),
			PRIMARY KEY (doll_id, peer_id),
			FOREIGN KEY (doll_id) REFERENCES dolls(doll_id)
		);
		CREATE TABLE IF NOT EXISTS peer_bindings (
			doll_id TEXT NOT NULL,
			binding_id TEXT NOT NULL,
			peer_id TEXT NOT NULL,
			gateway_instance TEXT NOT NULL,
			transport TEXT NOT NULL,
			account_namespace TEXT NOT NULL,
			account_subject TEXT NOT NULL,
			binding_json TEXT NOT NULL,
			revoked_at TEXT,
			PRIMARY KEY (doll_id, binding_id),
			UNIQUE (doll_id, gateway_instance, transport, account_namespace, account_subject),
			FOREIGN KEY (doll_id, peer_id) REFERENCES peer_identities(doll_id, peer_id)
		);
		CREATE INDEX IF NOT EXISTS peer_bindings_peer ON peer_bindings(doll_id, peer_id);
		CREATE TABLE IF NOT EXISTS peer_evidence (
			doll_id TEXT NOT NULL,
			evidence_id TEXT NOT NULL,
			evidence_json TEXT NOT NULL,
			observed_at TEXT NOT NULL DEFAULT (datetime('now')),
			PRIMARY KEY (doll_id, evidence_id),
			FOREIGN KEY (doll_id) REFERENCES dolls(doll_id)
		);
		CREATE TABLE IF NOT EXISTS peer_relationships (
			doll_id TEXT NOT NULL,
			peer_id TEXT NOT NULL,
			relationship_json TEXT NOT NULL,
			description_json TEXT,
			description_revision INTEGER NOT NULL DEFAULT 0,
			state_revision INTEGER NOT NULL DEFAULT 1,
			ended_at TEXT,
			PRIMARY KEY (doll_id, peer_id),
			FOREIGN KEY (doll_id, peer_id) REFERENCES peer_identities(doll_id, peer_id)
		);
		CREATE INDEX IF NOT EXISTS peer_relationships_active ON peer_relationships(doll_id, ended_at, peer_id);
		CREATE TABLE IF NOT EXISTS peer_primary_events (
			doll_id TEXT NOT NULL,
			sequence INTEGER NOT NULL,
			event_id TEXT NOT NULL,
			event_at TEXT NOT NULL,
			event_json TEXT NOT NULL,
			PRIMARY KEY (doll_id, sequence),
			UNIQUE (doll_id, event_id),
			FOREIGN KEY (doll_id) REFERENCES dolls(doll_id)
		);
		CREATE TABLE IF NOT EXISTS peer_primary_state (
			doll_id TEXT PRIMARY KEY,
			state_json TEXT NOT NULL,
			revision INTEGER NOT NULL,
			last_event_id TEXT NOT NULL,
			last_event_at TEXT NOT NULL,
			FOREIGN KEY (doll_id) REFERENCES dolls(doll_id)
		);
		CREATE TABLE IF NOT EXISTS peer_credentials (
			doll_id TEXT NOT NULL, credential_id TEXT NOT NULL, peer_id TEXT NOT NULL,
			method TEXT NOT NULL, secret BLOB NOT NULL, created_at TEXT NOT NULL,
			revoked_at TEXT, last_totp_step INTEGER NOT NULL DEFAULT 0, fingerprint BLOB,
			failed_attempts INTEGER NOT NULL DEFAULT 0, blocked_until TEXT,
			PRIMARY KEY (doll_id, credential_id),
			FOREIGN KEY (doll_id, peer_id) REFERENCES peer_identities(doll_id, peer_id)
		);
		CREATE INDEX IF NOT EXISTS peer_credentials_peer ON peer_credentials(doll_id, peer_id, revoked_at);
		CREATE TABLE IF NOT EXISTS peer_verification_consumptions (
			doll_id TEXT NOT NULL, nonce TEXT NOT NULL, credential_id TEXT NOT NULL,
			operation TEXT NOT NULL, consumed_at TEXT NOT NULL,
			PRIMARY KEY (doll_id, nonce)
		);
		CREATE TABLE IF NOT EXISTS peer_verification_limits (
			doll_id TEXT NOT NULL, peer_id TEXT NOT NULL, failures INTEGER NOT NULL,
			blocked_until TEXT, PRIMARY KEY(doll_id,peer_id)
		);
		CREATE TABLE IF NOT EXISTS peer_authority_decisions (
			doll_id TEXT NOT NULL,
			sequence INTEGER NOT NULL,
			decision_id TEXT NOT NULL,
			issued_at TEXT NOT NULL,
			tie_breaker TEXT NOT NULL,
			decision_json TEXT NOT NULL,
			PRIMARY KEY (doll_id, sequence),
			UNIQUE (doll_id, decision_id),
			FOREIGN KEY (doll_id) REFERENCES dolls(doll_id)
		);
		CREATE INDEX IF NOT EXISTS peer_authority_order ON peer_authority_decisions(doll_id, issued_at, tie_breaker, decision_id);
		CREATE TABLE IF NOT EXISTS peer_approval_consumptions (
			doll_id TEXT NOT NULL, consumption_id TEXT NOT NULL, decision_id TEXT NOT NULL,
			correlation_id TEXT NOT NULL, attempt_id TEXT NOT NULL, consumed_at TEXT NOT NULL,
			consumption_json TEXT NOT NULL,
			PRIMARY KEY (doll_id, consumption_id), UNIQUE (doll_id, decision_id), UNIQUE (doll_id, attempt_id),
			FOREIGN KEY (doll_id) REFERENCES dolls(doll_id)
		);
		CREATE TABLE IF NOT EXISTS peer_authority_delegation_events (
			doll_id TEXT NOT NULL,
			sequence INTEGER NOT NULL,
			event_id TEXT NOT NULL,
			delegation_id TEXT NOT NULL,
			event_at TEXT NOT NULL,
			tie_breaker TEXT NOT NULL,
			event_json TEXT NOT NULL,
			PRIMARY KEY (doll_id, sequence),
			UNIQUE (doll_id, event_id),
			FOREIGN KEY (doll_id) REFERENCES dolls(doll_id)
		);
		CREATE INDEX IF NOT EXISTS peer_authority_delegation_order ON peer_authority_delegation_events(doll_id, event_at, tie_breaker, event_id);
		CREATE TABLE IF NOT EXISTS peer_authority_clock (
			doll_id TEXT PRIMARY KEY,
			high_water_at TEXT NOT NULL,
			FOREIGN KEY (doll_id) REFERENCES dolls(doll_id)
		);
		CREATE TABLE IF NOT EXISTS dollcard_peer_imports (
			doll_id TEXT PRIMARY KEY, import_id TEXT NOT NULL, report_json TEXT NOT NULL,
			created_at TEXT NOT NULL, FOREIGN KEY (doll_id) REFERENCES dolls(doll_id)
		);
		CREATE TABLE IF NOT EXISTS dollcard_unverified_records (
			doll_id TEXT NOT NULL, import_id TEXT NOT NULL, kind TEXT NOT NULL,
			record_id TEXT NOT NULL, record_json TEXT NOT NULL,
			PRIMARY KEY(doll_id,kind,record_id),
			FOREIGN KEY (doll_id) REFERENCES dolls(doll_id)
		);
	`)
	if err != nil {
		return fmt.Errorf("peer identity tables: %v", err)
	}
	if exists, columnErr := columnExists(db, "peer_relationships", "state_revision"); columnErr != nil {
		return fmt.Errorf("peer relationship state revision: %v", columnErr)
	} else if !exists {
		if _, columnErr = db.Exec(`ALTER TABLE peer_relationships ADD COLUMN state_revision INTEGER NOT NULL DEFAULT 1`); columnErr != nil {
			return fmt.Errorf("peer relationship state revision migration: %v", columnErr)
		}
	}
	if exists, columnErr := columnExists(db, "peer_credentials", "fingerprint"); columnErr != nil {
		return fmt.Errorf("peer credential fingerprint schema: %v", columnErr)
	} else if !exists {
		if _, alterErr := db.Exec(`ALTER TABLE peer_credentials ADD COLUMN fingerprint BLOB`); alterErr != nil {
			return fmt.Errorf("peer credential fingerprint migration: %v", alterErr)
		}
	}
	if _, indexErr := db.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS peer_credentials_totp_fingerprint ON peer_credentials(doll_id,peer_id,fingerprint) WHERE method='totp' AND fingerprint IS NOT NULL`); indexErr != nil {
		return fmt.Errorf("peer credential fingerprint index: %v", indexErr)
	}

	// Core 4 M1: Network state table — Core-local persistent bookkeeping
	// for Doll Network identity, peer identity, and Body membership.
	_, err = db.Exec(`
		CREATE TABLE IF NOT EXISTS network_state (
			key         TEXT PRIMARY KEY,
			value       TEXT NOT NULL,
			created_at  TEXT NOT NULL DEFAULT (datetime('now')),
			updated_at  TEXT NOT NULL DEFAULT (datetime('now'))
		);
	`)
	if err != nil {
		return fmt.Errorf("network_state table: %v", err)
	}

	// Core 4 M3: Invitation store — durable invitation persistence
	// with atomic consumption for concurrency safety.
	_, err = db.Exec(`
		CREATE TABLE IF NOT EXISTS invitations (
			id            TEXT PRIMARY KEY,
			secret_hash   BLOB NOT NULL,
			expires_at    TEXT NOT NULL,
			consumed      INTEGER NOT NULL DEFAULT 0,
			endpoints_json TEXT NOT NULL DEFAULT '[]',
			created_at    TEXT NOT NULL DEFAULT (datetime('now'))
		);
	`)
	if err != nil {
		return fmt.Errorf("invitations table: %v", err)
	}
	invitationColumns := []struct {
		name string
		sql  string
	}{
		{"permissions_json", "ALTER TABLE invitations ADD COLUMN permissions_json TEXT NOT NULL DEFAULT '[]'"},
	}
	for _, column := range invitationColumns {
		exists, inspectErr := columnExists(db, "invitations", column.name)
		if inspectErr != nil {
			return inspectErr
		}
		if !exists {
			if _, alterErr := db.Exec(column.sql); alterErr != nil {
				return fmt.Errorf("migrate invitations %s: %v", column.name, alterErr)
			}
		}
	}

	// Core 4 Body Enrollment v1: Core signing identity, pending ceremonies,
	// durable Body credential bindings, and recoverable signed receipts.
	_, err = db.Exec(`
		CREATE TABLE IF NOT EXISTS enrollment_core_identity (
			singleton INTEGER PRIMARY KEY CHECK (singleton = 1),
			core_id TEXT NOT NULL UNIQUE,
			public_key BLOB NOT NULL,
			private_key BLOB NOT NULL
		);
		CREATE TABLE IF NOT EXISTS pending_enrollments (
			request_id TEXT PRIMARY KEY,
			mode TEXT NOT NULL,
			core_id TEXT NOT NULL,
			body_public_key BLOB NOT NULL,
			wg_public_key BLOB NOT NULL,
			body_nonce BLOB NOT NULL,
			code_verifier BLOB UNIQUE,
			invitation_id TEXT,
			metadata_json TEXT NOT NULL DEFAULT '{}',
			status TEXT NOT NULL,
			attempt_count INTEGER NOT NULL DEFAULT 0,
			approved_owner_id TEXT NOT NULL DEFAULT '',
			permissions_json TEXT NOT NULL DEFAULT '[]',
			created_at TEXT NOT NULL,
			expires_at TEXT NOT NULL,
			UNIQUE(body_public_key, body_nonce)
		);
		CREATE INDEX IF NOT EXISTS pending_enrollments_status_expiry
			ON pending_enrollments(status, expires_at);
		CREATE TABLE IF NOT EXISTS body_credentials (
			body_id TEXT PRIMARY KEY,
			public_key BLOB NOT NULL UNIQUE,
			key_version INTEGER NOT NULL,
			owner_id TEXT NOT NULL,
			permissions_json TEXT NOT NULL,
			membership_reference TEXT NOT NULL UNIQUE,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			revoked_at TEXT
		);
		CREATE TABLE IF NOT EXISTS enrollment_receipts (
			request_id TEXT PRIMARY KEY,
			receipt_json TEXT NOT NULL,
			FOREIGN KEY (request_id) REFERENCES pending_enrollments(request_id)
		);
		CREATE TABLE IF NOT EXISTS enrollment_result_nonces (
			request_id TEXT NOT NULL,
			nonce BLOB NOT NULL,
			consumed_at TEXT NOT NULL DEFAULT (datetime('now')),
			PRIMARY KEY (request_id, nonce),
			FOREIGN KEY (request_id) REFERENCES pending_enrollments(request_id)
		);
	`)
	if err != nil {
		return fmt.Errorf("body enrollment tables: %v", err)
	}

	// Core 5 M1.1: Core-owned Interaction Session lifecycle. External
	// conversation references are unique only while active; closing a session
	// permits an explicit Session Restart for the same Gateway conversation.
	_, err = db.Exec(`
		CREATE TABLE IF NOT EXISTS interaction_sessions (
			session_id TEXT PRIMARY KEY,
			owner_kind TEXT NOT NULL,
			owner_instance_id TEXT NOT NULL,
			external_conversation_ref TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		);
		CREATE INDEX IF NOT EXISTS interaction_sessions_active_owner
			ON interaction_sessions(status, owner_kind, owner_instance_id, created_at, session_id);
		CREATE UNIQUE INDEX IF NOT EXISTS interaction_sessions_active_conversation
			ON interaction_sessions(owner_kind, owner_instance_id, external_conversation_ref)
			WHERE status = 'active' AND external_conversation_ref <> '';
	`)
	if err != nil {
		return fmt.Errorf("interaction_sessions table: %v", err)
	}
	_, err = db.Exec(`
		CREATE TABLE IF NOT EXISTS interaction_session_messages (
			session_id TEXT NOT NULL,
			sequence INTEGER NOT NULL,
			message_id TEXT NOT NULL UNIQUE,
			turn_id TEXT NOT NULL DEFAULT '',
			role TEXT NOT NULL,
			content TEXT NOT NULL,
			provenance TEXT NOT NULL DEFAULT '',
			trust_level TEXT NOT NULL DEFAULT '',
			tool_call_id TEXT NOT NULL DEFAULT '',
			permission_request_id TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			PRIMARY KEY (session_id, sequence),
			FOREIGN KEY (session_id) REFERENCES interaction_sessions(session_id) ON DELETE CASCADE
		);
		CREATE INDEX IF NOT EXISTS interaction_session_messages_order
			ON interaction_session_messages(session_id, sequence);
	`)
	if err != nil {
		return fmt.Errorf("interaction_session_messages table: %v", err)
	}
	turnIDExists, err := columnExists(db, "interaction_session_messages", "turn_id")
	if err != nil {
		return fmt.Errorf("interaction_session_messages turn_id inspection: %v", err)
	}
	if !turnIDExists {
		if _, err := db.Exec(`ALTER TABLE interaction_session_messages ADD COLUMN turn_id TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("interaction_session_messages turn_id migration: %v", err)
		}
	}
	for _, column := range []struct{ name, definition string }{
		{"provenance", "TEXT NOT NULL DEFAULT ''"},
		{"trust_level", "TEXT NOT NULL DEFAULT ''"},
		{"tool_call_id", "TEXT NOT NULL DEFAULT ''"},
		{"permission_request_id", "TEXT NOT NULL DEFAULT ''"},
	} {
		exists, inspectErr := columnExists(db, "interaction_session_messages", column.name)
		if inspectErr != nil {
			return fmt.Errorf("interaction_session_messages %s inspection: %v", column.name, inspectErr)
		}
		if !exists {
			if _, alterErr := db.Exec(`ALTER TABLE interaction_session_messages ADD COLUMN ` + column.name + ` ` + column.definition); alterErr != nil {
				return fmt.Errorf("interaction_session_messages %s migration: %v", column.name, alterErr)
			}
		}
	}
	_, err = db.Exec(`
		CREATE TABLE IF NOT EXISTS interaction_session_participants (
			session_id TEXT NOT NULL,
			principal_id TEXT NOT NULL,
			joined_at TEXT NOT NULL,
			last_seen_at TEXT NOT NULL,
			PRIMARY KEY (session_id, principal_id),
			FOREIGN KEY (session_id) REFERENCES interaction_sessions(session_id) ON DELETE CASCADE
		);
		CREATE INDEX IF NOT EXISTS interaction_session_participants_principal
			ON interaction_session_participants(principal_id, session_id);
	`)
	if err != nil {
		return fmt.Errorf("interaction_session_participants table: %v", err)
	}
	_, err = db.Exec(`
		CREATE TABLE IF NOT EXISTS interaction_session_participant_sources (
			session_id TEXT NOT NULL,
			gateway_instance_id TEXT NOT NULL,
			platform TEXT NOT NULL,
			subject_id TEXT NOT NULL,
			principal_id TEXT NOT NULL,
			PRIMARY KEY (session_id, gateway_instance_id, platform, subject_id),
			FOREIGN KEY (session_id) REFERENCES interaction_sessions(session_id) ON DELETE CASCADE
		);
		CREATE INDEX IF NOT EXISTS interaction_session_participant_sources_principal
			ON interaction_session_participant_sources(session_id, principal_id);
	`)
	if err != nil {
		return fmt.Errorf("interaction_session_participant_sources table: %v", err)
	}
	_, err = db.Exec(`
		CREATE TABLE IF NOT EXISTS interaction_session_event_deliveries (
			delivery_id TEXT PRIMARY KEY,
			event_id TEXT NOT NULL UNIQUE,
			session_id TEXT NOT NULL,
			target_principal_id TEXT NOT NULL DEFAULT '',
			owner_kind TEXT NOT NULL,
			owner_instance_id TEXT NOT NULL,
			event_json TEXT NOT NULL,
			status TEXT NOT NULL,
			error TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			FOREIGN KEY (session_id) REFERENCES interaction_sessions(session_id) ON DELETE CASCADE
		);
		CREATE INDEX IF NOT EXISTS interaction_session_event_deliveries_pending
			ON interaction_session_event_deliveries(status, created_at, delivery_id);
	`)
	if err != nil {
		return fmt.Errorf("interaction_session_event_deliveries table: %v", err)
	}
	if exists, inspectErr := columnExists(db, "interaction_session_event_deliveries", "route_json"); inspectErr != nil {
		return inspectErr
	} else if !exists {
		if _, alterErr := db.Exec(`ALTER TABLE interaction_session_event_deliveries ADD COLUMN route_json TEXT NOT NULL DEFAULT ''`); alterErr != nil {
			return alterErr
		}
	}

	// Core 5 permission requests are Core-owned durable decisions. Continuation
	// state is stored on the same record; it is not a second action registry.
	_, err = db.Exec(`
		CREATE TABLE IF NOT EXISTS permission_requests (
			request_id TEXT PRIMARY KEY,
			doll_id TEXT NOT NULL,
			recipient_peer_id TEXT NOT NULL,
			origin TEXT NOT NULL,
			action TEXT NOT NULL DEFAULT '',
			question TEXT NOT NULL DEFAULT '',
			capability TEXT NOT NULL DEFAULT '',
			operation TEXT NOT NULL DEFAULT '',
			arguments_json TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL,
			created_at TEXT NOT NULL,
			expires_at TEXT NOT NULL,
			resolved_at TEXT,
			resolving_authority TEXT NOT NULL DEFAULT '',
			approval_use TEXT NOT NULL DEFAULT '',
			correlation_json TEXT NOT NULL DEFAULT '{}',
			continuation_status TEXT NOT NULL DEFAULT '',
			continuation_result_json TEXT NOT NULL DEFAULT '',
			continuation_updated_at TEXT,
			notification_status TEXT NOT NULL DEFAULT '',
			notification_lease_until TEXT,
			notification_delivered_at TEXT,
			notification_attempts INTEGER NOT NULL DEFAULT 0,
			notification_error TEXT NOT NULL DEFAULT ''
		);
		CREATE INDEX IF NOT EXISTS permission_requests_pending
			ON permission_requests(status, created_at, request_id);
	`)
	if err != nil {
		return fmt.Errorf("permission_requests table: %v", err)
	}
	permissionColumns := []struct {
		name string
		sql  string
	}{
		{"continuation_status", "ALTER TABLE permission_requests ADD COLUMN continuation_status TEXT NOT NULL DEFAULT ''"},
		{"continuation_result_json", "ALTER TABLE permission_requests ADD COLUMN continuation_result_json TEXT NOT NULL DEFAULT ''"},
		{"continuation_updated_at", "ALTER TABLE permission_requests ADD COLUMN continuation_updated_at TEXT"},
		{"notification_status", "ALTER TABLE permission_requests ADD COLUMN notification_status TEXT NOT NULL DEFAULT ''"},
		{"notification_lease_until", "ALTER TABLE permission_requests ADD COLUMN notification_lease_until TEXT"},
		{"notification_delivered_at", "ALTER TABLE permission_requests ADD COLUMN notification_delivered_at TEXT"},
		{"notification_attempts", "ALTER TABLE permission_requests ADD COLUMN notification_attempts INTEGER NOT NULL DEFAULT 0"},
		{"notification_error", "ALTER TABLE permission_requests ADD COLUMN notification_error TEXT NOT NULL DEFAULT ''"},
		{"approval_use", "ALTER TABLE permission_requests ADD COLUMN approval_use TEXT NOT NULL DEFAULT ''"},
	}
	for _, column := range permissionColumns {
		exists, inspectErr := columnExists(db, "permission_requests", column.name)
		if inspectErr != nil {
			return inspectErr
		}
		if !exists {
			if _, alterErr := db.Exec(column.sql); alterErr != nil {
				return fmt.Errorf("permission_requests migration %s: %v", column.name, alterErr)
			}
		}
	}
	// M8.3 approved rows predate approval_use and are necessarily approve-once.
	// Materialize that meaning during the additive upgrade so replay and
	// continuation dispatch remain durable across subsequent opens.
	if _, err = db.Exec(`UPDATE permission_requests SET approval_use = ? WHERE status = ? AND approval_use = ''`, peer.GrantOneTime, permissionrequest.StatusApproved); err != nil {
		return fmt.Errorf("permission_requests approval-use migration: %v", err)
	}
	_, err = db.Exec(`
		CREATE TABLE IF NOT EXISTS permission_request_presentations (
			request_id TEXT PRIMARY KEY,
			session_id TEXT NOT NULL,
			delivery_id TEXT NOT NULL UNIQUE,
			created_at TEXT NOT NULL,
			FOREIGN KEY (request_id) REFERENCES permission_requests(request_id) ON DELETE CASCADE,
			FOREIGN KEY (session_id) REFERENCES interaction_sessions(session_id) ON DELETE CASCADE,
			FOREIGN KEY (delivery_id) REFERENCES interaction_session_event_deliveries(delivery_id) ON DELETE CASCADE
		);
	`)
	if err != nil {
		return fmt.Errorf("permission_request_presentations table: %v", err)
	}

	return nil
}

// SaveDoll inserts or replaces a Doll's ordinary state, keyed by its stable
// DollID. self_json is initialized when the row is created, but an update never
// replaces it: ReplaceSelf is the only revision-controlled Self mutation path.
// This persistence-boundary rule prevents stale whole-Doll snapshots from
// overwriting a newer Self written through another process or DB connection.
// The doll row and any memory changes are applied atomically in a single
// SQLite transaction. If Memories.Items is nil, existing memories are
// preserved untouched; if non-nil (including empty slice), they are replaced.
func (s *store) SaveDoll(ctx context.Context, state *dollstate.DollState) error {
	if state == nil || state.Identity.DollID == "" {
		return ErrInvalidDollID
	}

	identityJSON, err := json.Marshal(state.Identity)
	if err != nil {
		return fmt.Errorf("%w: identity: %v", ErrCannotSave, err)
	}
	soulJSON, err := json.Marshal(state.Soul)
	if err != nil {
		return fmt.Errorf("%w: soul: %v", ErrCannotSave, err)
	}
	provenanceJSON, err := json.Marshal(state.Provenance)
	if err != nil {
		return fmt.Errorf("%w: provenance: %v", ErrCannotSave, err)
	}
	selfJSON, err := json.Marshal(state.Self)
	if err != nil {
		return fmt.Errorf("%w: self: %v", ErrCannotSave, err)
	}
	avatarJSON, err := json.Marshal(state.Avatar)
	if err != nil {
		return fmt.Errorf("%w: avatar: %v", ErrCannotSave, err)
	}
	preferencesJSON, err := json.Marshal(state.Preferences)
	if err != nil {
		return fmt.Errorf("%w: preferences: %v", ErrCannotSave, err)
	}
	secretsJSON, err := json.Marshal(state.Secrets)
	if err != nil {
		return fmt.Errorf("%w: secrets: %v", ErrCannotSave, err)
	}
	authJSON, err := json.Marshal(state.Auth)
	if err != nil {
		return fmt.Errorf("%w: auth: %v", ErrCannotSave, err)
	}
	extensionsJSON, err := json.Marshal(state.ExtensionData)
	if err != nil {
		return fmt.Errorf("%w: extensions: %v", ErrCannotSave, err)
	}

	// Marshal Drives and Goals for JSON columns.
	// We track whether each was explicitly provided (non-nil Items) so we can
	// preserve existing column values when the caller means "don't touch".
	var (
		drivesJSON, goalsJSON, intentionsJSON []byte
		hasDrives, hasGoals, hasIntentions    bool
		hasAvatar, hasPreferences             bool
		hasSecrets, hasAuth                   bool
	)
	if state.Avatar.Assets != nil {
		hasAvatar = true
	}
	if state.Preferences.Values != nil {
		hasPreferences = true
	}
	if state.Secrets.Items != nil {
		hasSecrets = true
	}
	if state.Auth.Token != "" || state.Auth.ExpiresAt != "" {
		hasAuth = true
	}
	if state.Drives.Items != nil {
		drivesJSON, err = json.Marshal(state.Drives)
		if err != nil {
			return fmt.Errorf("%w: drives: %v", ErrCannotSave, err)
		}
		hasDrives = true
	}
	if state.Goals.Items != nil {
		goalsJSON, err = json.Marshal(state.Goals)
		if err != nil {
			return fmt.Errorf("%w: goals: %v", ErrCannotSave, err)
		}
		hasGoals = true
	}
	if state.Intentions.Items != nil {
		intentionsJSON, err = json.Marshal(state.Intentions)
		if err != nil {
			return fmt.Errorf("%w: intentions: %v", ErrCannotSave, err)
		}
		hasIntentions = true
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("%w: begin tx: %v", ErrCannotSave, err)
	}
	defer tx.Rollback() // no-op if Commit succeeds

	now := time.Now().UTC().Format(time.RFC3339)

	// Determine the final JSON values for drives_json and goals_json columns.
	// If the caller provided non-nil Items we use the marshaled value;
	// otherwise we read the existing column to preserve it (nil-preserve semantic).
	var drivesStr, goalsStr, intentionsStr, avatarStr, preferencesStr, secretsStr, authStr, extensionsStr string
	if err := tx.QueryRowContext(ctx,
		`SELECT drives_json, goals_json, intentions_json, avatar_json, preferences_json, secrets_json, auth_json, extensions_json FROM dolls WHERE doll_id = ?`,
		state.Identity.DollID,
	).Scan(&drivesStr, &goalsStr, &intentionsStr, &avatarStr, &preferencesStr, &secretsStr, &authStr, &extensionsStr); err != nil {
		if err != sql.ErrNoRows {
			return fmt.Errorf("%w: read existing drives/goals/intentions: %v", ErrCannotSave, err)
		}
		// New doll — use default empty JSON array.
		drivesStr = "[]"
		goalsStr = "[]"
		intentionsStr = "[]"
		avatarStr = "{}"
		preferencesStr = "{}"
		secretsStr = "{}"
		authStr = "{}"
		extensionsStr = "{}"
	}
	if hasDrives {
		drivesStr = string(drivesJSON)
	}
	if hasGoals {
		goalsStr = string(goalsJSON)
	}
	if hasIntentions {
		intentionsStr = string(intentionsJSON)
	}
	if hasAvatar {
		avatarStr = string(avatarJSON)
	}
	if hasPreferences {
		preferencesStr = string(preferencesJSON)
	}
	if hasSecrets {
		secretsStr = string(secretsJSON)
	}
	if hasAuth {
		authStr = string(authJSON)
	}
	if state.ExtensionData != nil {
		extensionsStr = string(extensionsJSON)
	}

	_, err = tx.ExecContext(ctx,
		`INSERT INTO dolls (doll_id, version, identity_json, soul_json, provenance_json, self_json, avatar_json, preferences_json, drives_json, goals_json, intentions_json, secrets_json, auth_json, extensions_json, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(doll_id) DO UPDATE SET
			version=excluded.version,
			identity_json=excluded.identity_json,
			soul_json=excluded.soul_json,
			provenance_json=excluded.provenance_json,
			avatar_json=excluded.avatar_json,
			preferences_json=excluded.preferences_json,
			drives_json=excluded.drives_json,
			goals_json=excluded.goals_json,
			intentions_json=excluded.intentions_json,
			secrets_json=excluded.secrets_json,
			auth_json=excluded.auth_json,
			extensions_json=excluded.extensions_json,
			updated_at=excluded.updated_at`,
		state.Identity.DollID, state.Version,
		string(identityJSON), string(soulJSON), string(provenanceJSON), string(selfJSON),
		avatarStr, preferencesStr, drivesStr, goalsStr, intentionsStr, secretsStr, authStr, extensionsStr,
		now, now,
	)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrCannotSave, err)
	}

	// Persist MemoryItems: nil = leave untouched, non-nil = replace.
	if state.Memories.Items != nil {
		if _, err := tx.ExecContext(ctx, `DELETE FROM memories WHERE doll_id = ?`, state.Identity.DollID); err != nil {
			return fmt.Errorf("%w: delete memories: %v", ErrCannotSave, err)
		}
		if len(state.Memories.Items) > 0 {
			for i := range state.Memories.Items {
				m := &state.Memories.Items[i]
				if _, err := tx.ExecContext(ctx,
					`INSERT INTO memories (doll_id, seq, mem_id, interaction_id, kind, content, timestamp)
					 VALUES (?, ?, ?, ?, ?, ?, ?)`,
					state.Identity.DollID, m.Sequence, m.ID, m.InteractionID, m.Kind, m.Content, m.Timestamp,
				); err != nil {
					return fmt.Errorf("%w: insert memory %q: %v", ErrCannotSave, m.ID, err)
				}
			}
		}
	}

	return tx.Commit()
}

// BeginDollCardRestore atomically publishes a fresh Doll in a non-runnable
// restore stage. Repeating the same restore is resumable; a different card or
// pre-existing Doll is a conflict and is never overwritten.
func (s *store) BeginDollCardRestore(ctx context.Context, state *dollstate.DollState, restoreID string) (string, error) {
	if state == nil || state.Identity.DollID == "" || restoreID == "" {
		return "", ErrInvalidDollID
	}
	encoded, err := encodeDollCardRestoreState(state)
	if err != nil {
		return "", err
	}
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return "", fmt.Errorf("%w: acquire DollCard restore writer: %v", ErrCannotSave, err)
	}
	defer conn.Close()
	if _, err = conn.ExecContext(ctx, `PRAGMA busy_timeout=5000`); err != nil {
		return "", fmt.Errorf("%w: configure DollCard restore writer: %v", ErrCannotSave, err)
	}
	if _, err = conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		return "", fmt.Errorf("%w: begin DollCard restore: %v", ErrCannotSave, err)
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(context.Background(), `ROLLBACK`)
		}
	}()
	var existingID, status string
	lookupErr := conn.QueryRowContext(ctx, `SELECT restore_id,status FROM dollcard_restores WHERE doll_id=?`, state.Identity.DollID).Scan(&existingID, &status)
	if lookupErr == nil {
		if existingID != restoreID {
			return "", ErrRestoreConflict
		}
		return status, nil
	}
	if !errors.Is(lookupErr, sql.ErrNoRows) {
		return "", fmt.Errorf("%w: inspect DollCard restore: %v", ErrCannotSave, lookupErr)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	result, err := conn.ExecContext(ctx, `INSERT INTO dolls
		(doll_id,version,identity_json,soul_json,provenance_json,self_json,avatar_json,preferences_json,drives_json,goals_json,intentions_json,extensions_json,created_at,updated_at)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(doll_id) DO NOTHING`,
		state.Identity.DollID, state.Version, encoded.identity, encoded.soul, encoded.provenance, encoded.self,
		encoded.avatar, encoded.preferences, encoded.drives, encoded.goals, encoded.intentions, encoded.extensions, now, now)
	if err != nil {
		return "", fmt.Errorf("%w: create DollCard Doll: %v", ErrCannotSave, err)
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return "", fmt.Errorf("%w: inspect DollCard create: %v", ErrCannotSave, err)
	}
	if rows != 1 {
		return "", ErrRestoreConflict
	}
	if _, err = conn.ExecContext(ctx, `INSERT INTO dollcard_restores(doll_id,restore_id,status,created_at,updated_at) VALUES(?,?,'pending',?,?)`, state.Identity.DollID, restoreID, now, now); err != nil {
		return "", fmt.Errorf("%w: checkpoint DollCard restore: %v", ErrCannotSave, err)
	}
	if _, err = conn.ExecContext(ctx, `COMMIT`); err != nil {
		return "", fmt.Errorf("%w: commit DollCard restore: %v", ErrCannotSave, err)
	}
	committed = true
	return "created", nil
}

// CompleteDollCardRestore atomically activates the final Intention set only
// after the external Memory Provider has completed its own import boundary.
func (s *store) CompleteDollCardRestore(ctx context.Context, dollID, restoreID string, staged, final dollstate.Intentions, reportJSON []byte) error {
	if len(reportJSON) == 0 || !json.Valid(reportJSON) {
		return fmt.Errorf("%w: invalid DollCard restore report", ErrCannotSave)
	}
	stagedJSON, err := json.Marshal(staged)
	if err != nil {
		return fmt.Errorf("%w: staged intentions: %v", ErrCannotSave, err)
	}
	intentionsJSON, err := json.Marshal(final)
	if err != nil {
		return fmt.Errorf("%w: intentions: %v", ErrCannotSave, err)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("%w: begin DollCard completion: %v", ErrCannotSave, err)
	}
	defer tx.Rollback()
	var status string
	if err = tx.QueryRowContext(ctx, `SELECT status FROM dollcard_restores WHERE doll_id=? AND restore_id=?`, dollID, restoreID).Scan(&status); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrRestoreConflict
		}
		return fmt.Errorf("%w: read DollCard checkpoint: %v", ErrCannotSave, err)
	}
	if status == "completed" {
		return nil
	}
	result, err := tx.ExecContext(ctx, `UPDATE dolls SET intentions_json=?,updated_at=? WHERE doll_id=? AND intentions_json=?`, string(intentionsJSON), time.Now().UTC().Format(time.RFC3339Nano), dollID, string(stagedJSON))
	if err != nil {
		return fmt.Errorf("%w: activate restored intentions: %v", ErrCannotSave, err)
	}
	if rows, rowsErr := result.RowsAffected(); rowsErr != nil || rows != 1 {
		return ErrRestoreConflict
	}
	if _, err = tx.ExecContext(ctx, `UPDATE dollcard_restores SET status='completed',report_json=?,updated_at=? WHERE doll_id=? AND restore_id=? AND status='pending'`, string(reportJSON), time.Now().UTC().Format(time.RFC3339Nano), dollID, restoreID); err != nil {
		return fmt.Errorf("%w: complete DollCard checkpoint: %v", ErrCannotSave, err)
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("%w: commit DollCard completion: %v", ErrCannotSave, err)
	}
	return nil
}

func (s *store) LoadDollCardRestoreReport(ctx context.Context, dollID, restoreID string) ([]byte, error) {
	var status, report string
	if err := s.db.QueryRowContext(ctx, `SELECT status,report_json FROM dollcard_restores WHERE doll_id=? AND restore_id=?`, dollID, restoreID).Scan(&status, &report); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrRestoreConflict
		}
		return nil, fmt.Errorf("%w: load DollCard restore report: %v", ErrCannotDecode, err)
	}
	if status != "completed" || !json.Valid([]byte(report)) || report == "{}" {
		return nil, ErrRestoreConflict
	}
	return []byte(report), nil
}

type encodedDollCardState struct {
	identity, soul, provenance, self, avatar, preferences, drives, goals, intentions, extensions string
}

func encodeDollCardRestoreState(state *dollstate.DollState) (encodedDollCardState, error) {
	values := []any{state.Identity, state.Soul, state.Provenance, state.Self, state.Avatar, state.Preferences, state.Drives, state.Goals, state.Intentions, state.ExtensionData}
	encoded := make([]string, len(values))
	for index, value := range values {
		data, err := json.Marshal(value)
		if err != nil {
			return encodedDollCardState{}, fmt.Errorf("%w: DollCard state: %v", ErrCannotSave, err)
		}
		encoded[index] = string(data)
	}
	return encodedDollCardState{identity: encoded[0], soul: encoded[1], provenance: encoded[2], self: encoded[3], avatar: encoded[4], preferences: encoded[5], drives: encoded[6], goals: encoded[7], intentions: encoded[8], extensions: encoded[9]}, nil
}

// LoadDoll retrieves a Doll's state by its stable DollID.
func (s *store) LoadDoll(ctx context.Context, dollID string) (*dollstate.DollState, error) {
	if dollID == "" {
		return nil, ErrInvalidDollID
	}

	var (
		version                                               int
		identityJSON, soulJSON, provenanceJSON                string
		selfJSON, avatarJSON, preferencesJSON                 string
		drivesJSON, goalsJSON                                 string
		intentionsJSON, secretsJSON, authJSON, extensionsJSON string
	)
	err := s.db.QueryRowContext(ctx,
		`SELECT version, identity_json, soul_json, provenance_json, self_json, avatar_json, preferences_json, drives_json, goals_json, intentions_json, secrets_json, auth_json, extensions_json
		 FROM dolls WHERE doll_id = ?`, dollID,
	).Scan(&version, &identityJSON, &soulJSON, &provenanceJSON, &selfJSON, &avatarJSON, &preferencesJSON, &drivesJSON, &goalsJSON, &intentionsJSON, &secretsJSON, &authJSON, &extensionsJSON)
	if err == sql.ErrNoRows {
		return nil, ErrDollNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("%w: load %q: %v", ErrCannotDecode, dollID, err)
	}

	state := dollstate.NewDollState()
	state.Version = version

	if err := json.Unmarshal([]byte(identityJSON), &state.Identity); err != nil {
		return nil, fmt.Errorf("%w: identity: %v", ErrCannotDecode, err)
	}
	if err := json.Unmarshal([]byte(soulJSON), &state.Soul); err != nil {
		return nil, fmt.Errorf("%w: soul: %v", ErrCannotDecode, err)
	}
	if provenanceJSON != "[]" {
		if err := json.Unmarshal([]byte(provenanceJSON), &state.Provenance); err != nil {
			return nil, fmt.Errorf("%w: provenance: %v", ErrCannotDecode, err)
		}
	}

	// Load Self — normal empty-object to empty struct.
	if selfJSON != "{}" {
		if err := json.Unmarshal([]byte(selfJSON), &state.Self); err != nil {
			return nil, fmt.Errorf("%w: self: %v", ErrCannotDecode, err)
		}
	}
	if avatarJSON != "{}" {
		if err := json.Unmarshal([]byte(avatarJSON), &state.Avatar); err != nil {
			return nil, fmt.Errorf("%w: avatar: %v", ErrCannotDecode, err)
		}
	}
	if preferencesJSON != "{}" {
		if err := json.Unmarshal([]byte(preferencesJSON), &state.Preferences); err != nil {
			return nil, fmt.Errorf("%w: preferences: %v", ErrCannotDecode, err)
		}
	}
	if secretsJSON != "{}" {
		if err := json.Unmarshal([]byte(secretsJSON), &state.Secrets); err != nil {
			return nil, fmt.Errorf("%w: secrets: %v", ErrCannotDecode, err)
		}
	}
	if authJSON != "{}" {
		if err := json.Unmarshal([]byte(authJSON), &state.Auth); err != nil {
			return nil, fmt.Errorf("%w: auth: %v", ErrCannotDecode, err)
		}
	}
	if extensionsJSON != "{}" && extensionsJSON != "null" {
		if err := json.Unmarshal([]byte(extensionsJSON), &state.ExtensionData); err != nil {
			return nil, fmt.Errorf("%w: extensions: %v", ErrCannotDecode, err)
		}
	}

	// Load Drives — normalize empty JSON array to nil for nil-preserve convention.
	if drivesJSON != "[]" {
		if err := json.Unmarshal([]byte(drivesJSON), &state.Drives); err != nil {
			return nil, fmt.Errorf("%w: drives: %v", ErrCannotDecode, err)
		}
	}
	if len(state.Drives.Items) == 0 {
		state.Drives.Items = nil
	}

	// Load Goals — same nil normalization.
	if goalsJSON != "[]" {
		if err := json.Unmarshal([]byte(goalsJSON), &state.Goals); err != nil {
			return nil, fmt.Errorf("%w: goals_json: %v", ErrCannotDecode, err)
		}
	}
	if len(state.Goals.Items) == 0 {
		state.Goals.Items = nil
	}

	// Load Intentions — same nil normalization.
	if intentionsJSON != "[]" {
		if err := json.Unmarshal([]byte(intentionsJSON), &state.Intentions); err != nil {
			return nil, fmt.Errorf("%w: intentions_json: %v", ErrCannotDecode, err)
		}
	}
	if len(state.Intentions.Items) == 0 {
		state.Intentions.Items = nil
	}

	// Load memories ordered by sequence.
	mrows, err := s.db.QueryContext(ctx,
		`SELECT seq, mem_id, interaction_id, kind, content, timestamp
		 FROM memories WHERE doll_id = ? ORDER BY seq`, dollID)
	if err != nil {
		return nil, fmt.Errorf("%w: query memories: %v", ErrCannotDecode, err)
	}
	defer mrows.Close()

	var items []dollstate.MemoryItem
	for mrows.Next() {
		var m dollstate.MemoryItem
		if err := mrows.Scan(&m.Sequence, &m.ID, &m.InteractionID, &m.Kind, &m.Content, &m.Timestamp); err != nil {
			return nil, fmt.Errorf("%w: scan memory: %v", ErrCannotDecode, err)
		}
		items = append(items, m)
	}
	if err := mrows.Err(); err != nil {
		return nil, fmt.Errorf("%w: iterate memories: %v", ErrCannotDecode, err)
	}
	if items != nil {
		state.Memories.Items = items
	}

	return &state, nil
}

// Close releases the database connection.
func (s *store) Close() error {
	return s.db.Close()
}
