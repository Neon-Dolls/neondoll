package persistence

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	peer "github.com/Neon-Dolls/neondoll/Core/Peer"
)

// AppendPrimaryAuthorityDecision commits the trusted actor check and the
// append-only decision in one SQLite write transaction. A release, transfer,
// binding revocation, or newer authentication observation racing this write
// therefore makes the write fail closed.
func (s *store) AppendPrimaryAuthorityDecision(ctx context.Context, dollID string, decision peer.AuthorityDecision, expectedPrimaryEventID string, actor peer.InteractionAttributionSnapshot) (peer.AuthorityDecision, error) {
	if err := decision.Validate(); err != nil {
		return peer.AuthorityDecision{}, err
	}
	if err := peer.ValidateEnforceableActionScope(decision.Action); err != nil {
		return peer.AuthorityDecision{}, err
	}
	w, err := s.beginImmediatePeerWrite(ctx)
	if err != nil {
		return peer.AuthorityDecision{}, err
	}
	defer w.rollback(context.Background())

	var stateJSON []byte
	if err = w.conn.QueryRowContext(ctx, `SELECT state_json FROM peer_primary_state WHERE doll_id=? AND last_event_id=?`, dollID, expectedPrimaryEventID).Scan(&stateJSON); err != nil {
		return peer.AuthorityDecision{}, peer.ErrStalePrimary
	}
	var state peer.PrimaryState
	if json.Unmarshal(stateJSON, &state) != nil || state.PeerID == "" || state.PeerID != actor.PeerID || decision.IssuerPeerID != actor.PeerID {
		return peer.AuthorityDecision{}, peer.ErrInsufficientAssurance
	}
	var bindingPeer peer.ID
	var revoked sql.NullString
	if err = w.conn.QueryRowContext(ctx, `SELECT peer_id,revoked_at FROM peer_bindings WHERE doll_id=? AND binding_id=?`, dollID, actor.BindingID).Scan(&bindingPeer, &revoked); err != nil || revoked.Valid || bindingPeer != actor.PeerID {
		return peer.AuthorityDecision{}, peer.ErrInsufficientAssurance
	}
	var evidenceJSON []byte
	if err = w.conn.QueryRowContext(ctx, `SELECT evidence_json FROM peer_evidence WHERE doll_id=? AND evidence_id=?`, dollID, actor.EvidenceID).Scan(&evidenceJSON); err != nil {
		return peer.AuthorityDecision{}, peer.ErrInsufficientAssurance
	}
	var evidence peer.TransportEvidence
	if json.Unmarshal(evidenceJSON, &evidence) != nil || !evidence.AuthenticatedAt.Equal(actor.AuthenticatedAt) || evidence.FreshUntil == nil || !evidence.FreshUntil.After(decision.IssuedAt) {
		return peer.AuthorityDecision{}, peer.ErrInsufficientAssurance
	}
	var sequence int
	if err = w.conn.QueryRowContext(ctx, `SELECT COALESCE(MAX(sequence),0)+1 FROM peer_authority_decisions WHERE doll_id=?`, dollID).Scan(&sequence); err != nil {
		return peer.AuthorityDecision{}, err
	}
	decision.TieBreaker = fmt.Sprintf("%020d", sequence)
	observedAt := decision.IssuedAt
	// The append order is Core-owned. If the wall clock moved backwards,
	// clamp to the latest committed timestamp so sequence remains the stable
	// final replay tie-breaker without rewriting history.
	effectiveFloor, latest, hasLatest, latestErr := authorityTimeFloor(ctx, w.conn, dollID, observedAt)
	if latestErr != nil {
		return peer.AuthorityDecision{}, latestErr
	}
	if hasLatest {
		if decision.IssuedAt.Before(latest.IssuedAt) {
			decision.IssuedAt = latest.IssuedAt
		}
	}
	if decision.ExpiresAt != nil && !decision.ExpiresAt.After(effectiveFloor) {
		return peer.AuthorityDecision{}, fmt.Errorf("%w: expiry must be after live authority time floor %s", peer.ErrInvalidDecision, effectiveFloor.Format(time.RFC3339Nano))
	}
	if decision.Effect == peer.EffectRevoke {
		var targetJSON []byte
		if err = w.conn.QueryRowContext(ctx, `SELECT decision_json FROM peer_authority_decisions WHERE doll_id=? AND decision_id=?`, dollID, decision.RevokesDecisionID).Scan(&targetJSON); err != nil {
			return peer.AuthorityDecision{}, peer.ErrInvalidDecision
		}
		var target peer.AuthorityDecision
		if json.Unmarshal(targetJSON, &target) != nil || target.Subject != decision.Subject || target.Action != decision.Action || !authorityBefore(target, decision) {
			return peer.AuthorityDecision{}, peer.ErrInvalidDecision
		}
	}
	if err = decision.Validate(); err != nil {
		return peer.AuthorityDecision{}, err
	}
	data, err := json.Marshal(decision)
	if err != nil {
		return peer.AuthorityDecision{}, err
	}
	if _, err = w.conn.ExecContext(ctx, `INSERT INTO peer_authority_decisions(doll_id,sequence,decision_id,issued_at,tie_breaker,decision_json) VALUES(?,?,?,?,?,?)`, dollID, sequence, decision.DecisionID, decision.IssuedAt.Format(time.RFC3339Nano), decision.TieBreaker, data); err != nil {
		return peer.AuthorityDecision{}, err
	}
	if err = w.commit(ctx); err != nil {
		return peer.AuthorityDecision{}, err
	}
	return decision, nil
}

func latestAuthorityDecision(ctx context.Context, conn *sql.Conn, dollID string) (peer.AuthorityDecision, bool, error) {
	rows, err := conn.QueryContext(ctx, `SELECT decision_json FROM peer_authority_decisions WHERE doll_id=?`, dollID)
	if err != nil {
		return peer.AuthorityDecision{}, false, err
	}
	defer rows.Close()
	var latest peer.AuthorityDecision
	found := false
	for rows.Next() {
		var data []byte
		var candidate peer.AuthorityDecision
		if err = rows.Scan(&data); err != nil {
			return peer.AuthorityDecision{}, false, err
		}
		if json.Unmarshal(data, &candidate) != nil || candidate.Validate() != nil {
			return peer.AuthorityDecision{}, false, peer.ErrInvalidDecision
		}
		if !found || authorityBefore(latest, candidate) {
			latest, found = candidate, true
		}
	}
	return latest, found, rows.Err()
}

func authorityTimeFloor(ctx context.Context, conn *sql.Conn, dollID string, observed time.Time) (time.Time, peer.AuthorityDecision, bool, error) {
	effective := observed.UTC()
	var stored string
	if err := conn.QueryRowContext(ctx, `SELECT high_water_at FROM peer_authority_clock WHERE doll_id=?`, dollID).Scan(&stored); err == nil {
		parsed, parseErr := time.Parse(time.RFC3339Nano, stored)
		if parseErr != nil {
			return time.Time{}, peer.AuthorityDecision{}, false, peer.ErrInvalidDecision
		}
		if effective.Before(parsed) {
			effective = parsed
		}
	} else if err != sql.ErrNoRows {
		return time.Time{}, peer.AuthorityDecision{}, false, err
	}
	latest, found, err := latestAuthorityDecision(ctx, conn, dollID)
	if err != nil {
		return time.Time{}, peer.AuthorityDecision{}, false, err
	}
	if found && effective.Before(latest.IssuedAt) {
		effective = latest.IssuedAt
	}
	return effective, latest, found, nil
}

func authorityBefore(left, right peer.AuthorityDecision) bool {
	if !left.IssuedAt.Equal(right.IssuedAt) {
		return left.IssuedAt.Before(right.IssuedAt)
	}
	if left.TieBreaker != right.TieBreaker {
		return left.TieBreaker < right.TieBreaker
	}
	return left.DecisionID < right.DecisionID
}

func (s *store) ListAuthorityDecisions(ctx context.Context, dollID string) ([]peer.AuthorityDecision, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT decision_json FROM peer_authority_decisions WHERE doll_id=? ORDER BY sequence`, dollID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var values []peer.AuthorityDecision
	for rows.Next() {
		var data []byte
		var value peer.AuthorityDecision
		if err = rows.Scan(&data); err != nil {
			return nil, err
		}
		if err = json.Unmarshal(data, &value); err != nil {
			return nil, err
		}
		values = append(values, value)
	}
	return values, rows.Err()
}

// LoadAuthorityDecisionsAt returns one transactionally consistent authority
// snapshot and advances a durable, monotonic evaluation clock. The latest
// committed decision is also a lower bound, covering restart during wall-clock
// rollback before any prior evaluation was checkpointed.
func (s *store) LoadAuthorityDecisionsAt(ctx context.Context, dollID string, observed time.Time) ([]peer.AuthorityDecision, time.Time, error) {
	if observed.IsZero() {
		return nil, time.Time{}, peer.ErrInvalidDecision
	}
	w, err := s.beginImmediatePeerWrite(ctx)
	if err != nil {
		return nil, time.Time{}, err
	}
	defer w.rollback(context.Background())
	effective, _, _, err := authorityTimeFloor(ctx, w.conn, dollID, observed)
	if err != nil {
		return nil, time.Time{}, err
	}
	if _, err = w.conn.ExecContext(ctx, `INSERT INTO peer_authority_clock(doll_id,high_water_at) VALUES(?,?) ON CONFLICT(doll_id) DO UPDATE SET high_water_at=excluded.high_water_at`, dollID, effective.Format(time.RFC3339Nano)); err != nil {
		return nil, time.Time{}, err
	}
	rows, err := w.conn.QueryContext(ctx, `SELECT decision_json FROM peer_authority_decisions WHERE doll_id=? ORDER BY sequence`, dollID)
	if err != nil {
		return nil, time.Time{}, err
	}
	var records []peer.AuthorityDecision
	for rows.Next() {
		var data []byte
		var record peer.AuthorityDecision
		if err = rows.Scan(&data); err != nil {
			rows.Close()
			return nil, time.Time{}, err
		}
		if json.Unmarshal(data, &record) != nil {
			rows.Close()
			return nil, time.Time{}, peer.ErrInvalidDecision
		}
		records = append(records, record)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return nil, time.Time{}, err
	}
	rows.Close()
	if err = w.commit(ctx); err != nil {
		return nil, time.Time{}, err
	}
	return records, effective, nil
}
