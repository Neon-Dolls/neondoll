package persistence

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	peer "github.com/Neon-Dolls/neondoll/Core/Peer"
	"time"
)

func (s *store) SavePrimaryDecision(ctx context.Context, dollID string, value peer.PrimaryDecision) error {
	data, _ := json.Marshal(value)
	_, err := s.db.ExecContext(ctx, `INSERT INTO peer_primary_decisions(doll_id,decision_id,decision_json) VALUES(?,?,?)`, dollID, value.DecisionID, data)
	return err
}
func (s *store) LoadPrimaryDecision(ctx context.Context, dollID, id string) (peer.PrimaryDecision, error) {
	var data []byte
	var consumed sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT decision_json,consumed_at FROM peer_primary_decisions WHERE doll_id=? AND decision_id=?`, dollID, id).Scan(&data, &consumed)
	if errors.Is(err, sql.ErrNoRows) {
		return peer.PrimaryDecision{}, peer.ErrPrimaryDecisionNotFound
	}
	if err != nil {
		return peer.PrimaryDecision{}, err
	}
	var value peer.PrimaryDecision
	if err = json.Unmarshal(data, &value); err != nil {
		return value, err
	}
	if consumed.Valid {
		at, e := time.Parse(time.RFC3339Nano, consumed.String)
		if e != nil {
			return value, e
		}
		value.ConsumedAt = &at
	}
	return value, nil
}
