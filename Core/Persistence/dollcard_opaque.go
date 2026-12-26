package persistence

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

// DollCardOpaqueSection retains an optional section Core does not understand.
// Index and payload bytes are copied verbatim; they never become executable
// state merely because they survived a migration.
type DollCardOpaqueSection struct {
	SectionID string
	IndexJSON []byte
	Payloads  map[string][]byte
}

func (s *store) SaveDollCardOpaqueSections(ctx context.Context, dollID string, values []DollCardOpaqueSection) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, value := range values {
		if value.SectionID == "" || !json.Valid(value.IndexJSON) {
			return ErrCannotSave
		}
		payloads, marshalErr := json.Marshal(value.Payloads)
		if marshalErr != nil {
			return marshalErr
		}
		var existingIndex, existingPayloads []byte
		err = tx.QueryRowContext(ctx, `SELECT index_json,payloads_json FROM dollcard_opaque_sections WHERE doll_id=? AND section_id=?`, dollID, value.SectionID).Scan(&existingIndex, &existingPayloads)
		if err == nil {
			if string(existingIndex) != string(value.IndexJSON) || string(existingPayloads) != string(payloads) {
				return ErrRestoreConflict
			}
			continue
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO dollcard_opaque_sections(doll_id,section_id,index_json,payloads_json) VALUES(?,?,?,?)`, dollID, value.SectionID, value.IndexJSON, payloads); err != nil {
			return fmt.Errorf("%w: opaque section: %v", ErrCannotSave, err)
		}
	}
	return tx.Commit()
}

func (s *store) LoadDollCardOpaqueSections(ctx context.Context, dollID string) ([]DollCardOpaqueSection, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT section_id,index_json,payloads_json FROM dollcard_opaque_sections WHERE doll_id=? ORDER BY section_id`, dollID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []DollCardOpaqueSection
	for rows.Next() {
		var value DollCardOpaqueSection
		var payloads []byte
		if err = rows.Scan(&value.SectionID, &value.IndexJSON, &payloads); err != nil {
			return nil, err
		}
		if err = json.Unmarshal(payloads, &value.Payloads); err != nil {
			return nil, ErrCannotDecode
		}
		result = append(result, value)
	}
	return result, rows.Err()
}
