package persistence

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	ws "github.com/Neon-Dolls/neondoll/DollLink/WebSocket"
	"github.com/Neon-Dolls/neondoll/DollState"
)

var _ ws.SensorObservationStore = (*store)(nil)

func (s *store) AdmitSensorObservation(ctx context.Context, bodyID string, value ws.SensorObservation) (ws.SensorAdmission, error) {
	value.BodyID = bodyID
	encoded, err := json.Marshal(value)
	if err != nil {
		return ws.SensorAdmission{}, fmt.Errorf("encode sensor observation: %w", err)
	}
	result, err := s.db.ExecContext(ctx, `INSERT INTO body_sensor_observations
		(body_id, event_id, observation_json, delivered, created_at) VALUES (?, ?, ?, 0, ?)
		ON CONFLICT(body_id, event_id) DO NOTHING`, bodyID, value.ID, string(encoded), formatTime(time.Now().UTC()))
	if err != nil {
		return ws.SensorAdmission{}, fmt.Errorf("admit sensor observation: %w", err)
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return ws.SensorAdmission{}, err
	}
	if rows == 1 {
		return ws.SensorAdmission{Observation: value}, nil
	}
	var existingJSON string
	var delivered int
	err = s.db.QueryRowContext(ctx, `SELECT observation_json, delivered FROM body_sensor_observations WHERE body_id = ? AND event_id = ?`, bodyID, value.ID).Scan(&existingJSON, &delivered)
	if errors.Is(err, sql.ErrNoRows) {
		return ws.SensorAdmission{}, fmt.Errorf("sensor observation conflict disappeared")
	}
	if err != nil {
		return ws.SensorAdmission{}, err
	}
	if existingJSON != string(encoded) {
		return ws.SensorAdmission{}, fmt.Errorf("sensor observation event id reused with different content")
	}
	return ws.SensorAdmission{Observation: value, Delivered: delivered != 0, Duplicate: true}, nil
}

func (s *store) CommitSensorObservation(ctx context.Context, bodyID, eventID, dollID string) error {
	if strings.TrimSpace(bodyID) == "" || strings.TrimSpace(eventID) == "" || strings.TrimSpace(dollID) == "" {
		return fmt.Errorf("sensor observation delivery identity is incomplete")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var observationJSON string
	var delivered int
	if err := tx.QueryRowContext(ctx, `SELECT observation_json, delivered FROM body_sensor_observations WHERE body_id = ? AND event_id = ?`, bodyID, eventID).Scan(&observationJSON, &delivered); err != nil {
		return fmt.Errorf("load admitted sensor observation: %w", err)
	}
	if delivered != 0 {
		return tx.Commit()
	}
	var observation ws.SensorObservation
	if err := json.Unmarshal([]byte(observationJSON), &observation); err != nil {
		return fmt.Errorf("decode admitted sensor observation: %w", err)
	}
	var nextSequence int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq), -1) + 1 FROM memories WHERE doll_id = ?`, dollID).Scan(&nextSequence); err != nil {
		return fmt.Errorf("select sensor observation sequence: %w", err)
	}
	memoryID := "body-sensor:" + bodyID + ":" + eventID
	if _, err := tx.ExecContext(ctx, `INSERT INTO memories (doll_id, seq, mem_id, interaction_id, kind, content, timestamp)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, dollID, nextSequence, memoryID, memoryID, dollstate.KindObservation, observationJSON,
		observation.Payload.ObservedAt.UTC().Format(time.RFC3339Nano)); err != nil {
		return fmt.Errorf("deliver sensor observation to Doll: %w", err)
	}
	result, err := tx.ExecContext(ctx, `UPDATE body_sensor_observations SET delivered = 1, delivered_at = ?, doll_id = ?, memory_id = ?
		WHERE body_id = ? AND event_id = ? AND delivered = 0`, formatTime(time.Now().UTC()), dollID, memoryID, bodyID, eventID)
	if err != nil {
		return fmt.Errorf("complete sensor observation delivery: %w", err)
	}
	rows, err := result.RowsAffected()
	if err != nil || rows != 1 {
		return fmt.Errorf("sensor observation delivery lost admission")
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit sensor observation delivery: %w", err)
	}
	return nil
}
