package persistence

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	peer "github.com/Neon-Dolls/neondoll/Core/Peer"
)

type immediatePeerWrite struct {
	conn   *sql.Conn
	done   bool
	unlock func()
}

func (s *store) beginImmediatePeerWrite(ctx context.Context) (*immediatePeerWrite, error) {
	s.peerWriteMu.Lock()
	locked := true
	defer func() {
		if locked {
			s.peerWriteMu.Unlock()
		}
	}()
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	if _, err = conn.ExecContext(ctx, `PRAGMA busy_timeout = 5000`); err != nil {
		conn.Close()
		return nil, err
	}
	if _, err = conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		conn.Close()
		return nil, err
	}
	locked = false
	return &immediatePeerWrite{conn: conn, unlock: s.peerWriteMu.Unlock}, nil
}

func (w *immediatePeerWrite) rollback(ctx context.Context) {
	if w == nil || w.done {
		return
	}
	_, _ = w.conn.ExecContext(ctx, `ROLLBACK`)
	w.done = true
	_ = w.conn.Close()
	if w.unlock != nil {
		w.unlock()
		w.unlock = nil
	}
}

func (w *immediatePeerWrite) commit(ctx context.Context) error {
	if _, err := w.conn.ExecContext(ctx, `COMMIT`); err != nil {
		return err
	}
	w.done = true
	_ = w.conn.Close()
	if w.unlock != nil {
		w.unlock()
		w.unlock = nil
	}
	return nil
}

func (s *store) LoadPrimaryState(ctx context.Context, dollID string) (peer.PrimaryState, error) {
	events, err := s.ListPrimaryEvents(ctx, dollID)
	if err != nil {
		return peer.PrimaryState{}, err
	}
	return peer.ReplayPrimary(events)
}

func (s *store) ListPrimaryEvents(ctx context.Context, dollID string) ([]peer.PrimaryEvent, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT event_json FROM peer_primary_events WHERE doll_id=? ORDER BY sequence`, dollID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanPrimaryEvents(rows)
}

type primaryEventRows interface {
	Next() bool
	Scan(...any) error
	Err() error
}

func scanPrimaryEvents(rows primaryEventRows) ([]peer.PrimaryEvent, error) {
	var events []peer.PrimaryEvent
	for rows.Next() {
		var data []byte
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		var event peer.PrimaryEvent
		if err := json.Unmarshal(data, &event); err != nil {
			return nil, err
		}
		events = append(events, event)
	}
	return events, rows.Err()
}

func (s *store) ApplyPrimaryEvent(ctx context.Context, dollID string, event peer.PrimaryEvent, expectedLastEventID string) (peer.PrimaryState, error) {
	if err := event.ValidateRepresentation(peer.IndividualPrimaryRepresentation{}); err != nil {
		return peer.PrimaryState{}, err
	}
	write, err := s.beginImmediatePeerWrite(ctx)
	if err != nil {
		return peer.PrimaryState{}, err
	}
	defer write.rollback(context.Background())
	next, err := applyPrimaryEventConn(ctx, write.conn, dollID, event, expectedLastEventID)
	if err != nil {
		return peer.PrimaryState{}, err
	}
	if err = write.commit(ctx); err != nil {
		return peer.PrimaryState{}, err
	}
	return next, nil
}

func applyPrimaryEventConn(ctx context.Context, conn *sql.Conn, dollID string, event peer.PrimaryEvent, expectedLastEventID string) (peer.PrimaryState, error) {
	rows, err := conn.QueryContext(ctx, `SELECT event_json FROM peer_primary_events WHERE doll_id=? ORDER BY sequence`, dollID)
	if err != nil {
		return peer.PrimaryState{}, err
	}
	events, err := scanPrimaryEvents(rows)
	rows.Close()
	if err != nil {
		return peer.PrimaryState{}, err
	}
	current, err := peer.ReplayPrimary(events)
	if err != nil {
		return peer.PrimaryState{}, err
	}
	if current.LastEventID != expectedLastEventID {
		return peer.PrimaryState{}, peer.ErrStalePrimary
	}
	if len(events) > 0 && !event.At.After(events[len(events)-1].At) {
		event.At = events[len(events)-1].At.Add(time.Nanosecond)
	}
	if err = requireActivePrimaryTarget(ctx, conn, dollID, event); err != nil {
		return peer.PrimaryState{}, err
	}
	nextEvents := append(append([]peer.PrimaryEvent(nil), events...), event)
	next, err := peer.ReplayPrimary(nextEvents)
	if err != nil {
		return peer.PrimaryState{}, err
	}
	data, _ := json.Marshal(event)
	if _, err = conn.ExecContext(ctx, `INSERT INTO peer_primary_events(doll_id,sequence,event_id,event_at,event_json) VALUES(?,?,?,?,?)`, dollID, len(events)+1, event.EventID, event.At.Format(time.RFC3339Nano), data); err != nil {
		return peer.PrimaryState{}, err
	}
	stateJSON, _ := json.Marshal(next)
	if _, err = conn.ExecContext(ctx, `INSERT INTO peer_primary_state(doll_id,state_json,revision,last_event_id,last_event_at) VALUES(?,?,?,?,?)
		ON CONFLICT(doll_id) DO UPDATE SET state_json=excluded.state_json,revision=excluded.revision,last_event_id=excluded.last_event_id,last_event_at=excluded.last_event_at`, dollID, stateJSON, next.Revision, next.LastEventID, event.At.Format(time.RFC3339Nano)); err != nil {
		return peer.PrimaryState{}, err
	}
	return next, nil
}

func requireActivePrimaryTarget(ctx context.Context, conn *sql.Conn, dollID string, event peer.PrimaryEvent) error {
	var target peer.ID
	switch event.Type {
	case peer.PrimaryEstablish:
		target = event.PeerID
	case peer.PrimaryTransfer:
		target = event.TargetPeerID
	default:
		return nil
	}
	var exists int
	if err := conn.QueryRowContext(ctx, `SELECT 1 FROM peer_relationships WHERE doll_id=? AND peer_id=? AND ended_at IS NULL`, dollID, target).Scan(&exists); errors.Is(err, sql.ErrNoRows) {
		return peer.ErrRelationshipEnded
	} else if err != nil {
		return err
	}
	return nil
}
