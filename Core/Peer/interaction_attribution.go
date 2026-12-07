package peer

import (
	"context"
	"errors"
	"sync"
	"time"
)

var ErrAttributionMismatch = errors.New("peer: interaction attribution mismatch")

type InteractionAttributionSnapshot struct {
	PeerID          ID
	EvidenceID      string
	BindingID       string
	AuthenticatedAt time.Time
}

type InteractionAttribution struct {
	mu       sync.RWMutex
	snapshot InteractionAttributionSnapshot
	register func(context.Context, ID) error
}

func NewInteractionAttribution(evidence TransportEvidence) *InteractionAttribution {
	return &InteractionAttribution{snapshot: InteractionAttributionSnapshot{EvidenceID: evidence.EvidenceID, AuthenticatedAt: evidence.AuthenticatedAt}}
}

func (a *InteractionAttribution) SetInitialRecognized(id ID, bindingID string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.snapshot.PeerID, a.snapshot.BindingID = id, bindingID
}

func (a *InteractionAttribution) AuthorizeRegistration(ctx context.Context, register func(context.Context, ID) error) error {
	if a == nil || register == nil {
		return ErrAttributionMismatch
	}
	a.mu.Lock()
	a.register = register
	id := a.snapshot.PeerID
	a.mu.Unlock()
	if id != "" {
		return register(ctx, id)
	}
	return nil
}

func (a *InteractionAttribution) PublishRecognized(ctx context.Context, evidenceID string, id ID, bindingID string) error {
	if a == nil || evidenceID == "" || id == "" {
		return ErrAttributionMismatch
	}
	a.mu.RLock()
	if a.snapshot.EvidenceID != evidenceID {
		a.mu.RUnlock()
		return ErrAttributionMismatch
	}
	register := a.register
	a.mu.RUnlock()
	if register == nil {
		return ErrAttributionMismatch
	}
	if err := register(ctx, id); err != nil {
		return err
	}
	a.mu.Lock()
	if a.snapshot.EvidenceID != evidenceID {
		a.mu.Unlock()
		return ErrAttributionMismatch
	}
	a.snapshot.PeerID, a.snapshot.BindingID = id, bindingID
	a.mu.Unlock()
	return nil
}

func (a *InteractionAttribution) Snapshot() InteractionAttributionSnapshot {
	if a == nil {
		return InteractionAttributionSnapshot{}
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.snapshot
}

type interactionAttributionContextKey struct{}

func WithInteractionAttribution(ctx context.Context, attribution *InteractionAttribution) context.Context {
	return context.WithValue(ctx, interactionAttributionContextKey{}, attribution)
}

func InteractionAttributionFromContext(ctx context.Context) (*InteractionAttribution, bool) {
	attribution, ok := ctx.Value(interactionAttributionContextKey{}).(*InteractionAttribution)
	return attribution, ok && attribution != nil
}
