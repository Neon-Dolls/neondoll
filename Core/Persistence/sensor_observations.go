package persistence

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	ws "github.com/Neon-Dolls/neondoll/DollLink/WebSocket"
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

func (s *store) MarkSensorObservationDelivered(ctx context.Context, bodyID, eventID string) error {
	result, err := s.db.ExecContext(ctx, `UPDATE body_sensor_observations SET delivered = 1, delivered_at = ? WHERE body_id = ? AND event_id = ? AND delivered = 0`, formatTime(time.Now().UTC()), bodyID, eventID)
	if err != nil {
		return fmt.Errorf("mark sensor observation delivered: %w", err)
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if rows == 0 {
		var delivered int
		if err := s.db.QueryRowContext(ctx, `SELECT delivered FROM body_sensor_observations WHERE body_id = ? AND event_id = ?`, bodyID, eventID).Scan(&delivered); err != nil || delivered == 0 {
			return fmt.Errorf("sensor observation not admitted")
		}
	}
	return nil
}
