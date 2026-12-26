package interaction

import (
	"context"

	session "github.com/Neon-Dolls/neondoll/Core/Session"
	events "github.com/Neon-Dolls/neondoll/DollLink/Events"
)

// RecoveryObservationHandler is deliberately not a cognitive handler. Trusted
// Gateway ingress records the authenticated observation before calling it; the
// handler then terminally accepts every message without retaining or acting on
// its content. Recovery proof and replacement credentials are supplied only to
// the local neondollcard recover command, never through the durable queue.
type RecoveryObservationHandler struct{}

func NewRecoveryObservationHandler() *RecoveryObservationHandler {
	return &RecoveryObservationHandler{}
}

func (*RecoveryObservationHandler) HandleInteraction(context.Context, *session.InteractionSession, *events.Event) (*events.Event, error) {
	return nil, nil
}
