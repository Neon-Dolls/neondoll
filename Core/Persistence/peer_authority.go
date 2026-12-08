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
	// The append order is Core-owned. If the wall clock moved backwards,
	// clamp to the latest committed timestamp so sequence remains the stable
	// final replay tie-breaker without rewriting history.
	var latestJSON []byte
	latestErr := w.conn.QueryRowContext(ctx, `SELECT decision_json FROM peer_authority_decisions WHERE doll_id=? ORDER BY issued_at DESC,tie_breaker DESC,decision_id DESC LIMIT 1`, dollID).Scan(&latestJSON)
	if latestErr != nil && latestErr != sql.ErrNoRows {
		return peer.AuthorityDecision{}, latestErr
	}
	if latestErr == nil {
		var latest peer.AuthorityDecision
		if json.Unmarshal(latestJSON, &latest) != nil {
			return peer.AuthorityDecision{}, peer.ErrInvalidDecision
		}
		if decision.IssuedAt.Before(latest.IssuedAt) {
			decision.IssuedAt = latest.IssuedAt
		}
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
	rows, err := s.db.QueryContext(ctx, `SELECT decision_json FROM peer_authority_decisions WHERE doll_id=? ORDER BY issued_at,tie_breaker,decision_id`, dollID)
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
