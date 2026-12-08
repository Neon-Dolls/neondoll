package peer

import (
	"errors"
	"strings"
	"time"
	"unicode/utf8"
)

const DefaultRelationshipMaxTokens = 1000
const MaxRelationshipDisplayLabelRunes = 128

var (
	ErrRelationshipNotFound = errors.New("peer: relationship not found")
	ErrRelationshipEnded    = errors.New("peer: relationship ended")
	ErrStaleRelationship    = errors.New("peer: stale relationship revision")
	ErrRelationshipTooLarge = errors.New("peer: relationship description exceeds configured token budget")
	ErrPrimaryRelationship  = errors.New("peer: active Primary relationship cannot be ended")
	ErrPrimaryNotFound      = errors.New("peer: Primary allegiance not established")
	ErrStalePrimary         = errors.New("peer: stale Primary allegiance operation")
)

func EstimatedRelationshipTokens(content string) int {
	return (utf8.RuneCountInString(content) + 3) / 4
}

// RelationshipDescription is the Doll-authored portable understanding of a
// Peer relationship. It cannot mutate identity, Primary status, or authority.
type RelationshipDescription struct {
	SchemaVersion int       `json:"schema_version"`
	PeerID        ID        `json:"peer_id"`
	Revision      uint64    `json:"revision"`
	Content       string    `json:"content"`
	UpdatedAt     time.Time `json:"updated_at"`
	AuthoredBy    string    `json:"authored_by"`
	Provenance    string    `json:"provenance"`
}

func (d RelationshipDescription) Validate() error {
	if d.SchemaVersion != SchemaVersion || !validID(d.PeerID) || d.Revision == 0 || strings.TrimSpace(d.Content) == "" ||
		d.UpdatedAt.IsZero() || d.AuthoredBy != "doll" || strings.TrimSpace(d.Provenance) == "" {
		return ErrInvalidRelationship
	}
	return nil
}
