package interaction

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	peer "github.com/Neon-Dolls/neondoll/Core/Peer"
	session "github.com/Neon-Dolls/neondoll/Core/Session"
	events "github.com/Neon-Dolls/neondoll/DollLink/Events"
)

var ErrRecoveryOnly = errors.New("interaction: Doll is awaiting authenticated migration recovery")

// RecoveryHandler is deliberately not a cognitive handler. It accepts exactly
// one recovery command through trusted Gateway ingress; all normal chat and
// execution remain unavailable until the daemon is restarted in active mode.
type RecoveryHandler struct {
	peers    *peer.Service
	artifact peer.MigrationRecoveryArtifact
}

func NewRecoveryHandler(peers *peer.Service, artifact peer.MigrationRecoveryArtifact) (*RecoveryHandler, error) {
	if peers == nil || artifact.Validate() != nil {
		return nil, ErrInvalidRoute
	}
	return &RecoveryHandler{peers: peers, artifact: artifact}, nil
}

// Command syntax is ordinary authenticated chat:
//
//	/recover_dollcard <independent-proof> <passphrase|totp> <new-credential>
//
// Values are never returned or persisted in Session history.
func (h *RecoveryHandler) HandleInteraction(ctx context.Context, _ *session.InteractionSession, event *events.Event) (*events.Event, error) {
	if event == nil || event.Type != events.TypeMessage {
		return nil, ErrRecoveryOnly
	}
	payload, ok := event.Payload.(events.MessagePayload)
	if !ok {
		return nil, ErrRecoveryOnly
	}
	const prefix = "/recover_dollcard "
	if !strings.HasPrefix(payload.Text, prefix) {
		return nil, ErrRecoveryOnly
	}
	var request struct {
		Proof      string                `json:"proof"`
		Method     peer.CredentialMethod `json:"method"`
		Credential string                `json:"credential"`
	}
	if json.Unmarshal([]byte(strings.TrimPrefix(payload.Text, prefix)), &request) != nil || request.Proof == "" || request.Credential == "" {
		return nil, ErrRecoveryOnly
	}
	attribution, ok := CurrentPeerAttribution(ctx)
	if !ok || attribution.EvidenceID == "" {
		return nil, ErrRecoveryOnly
	}
	if _, err := h.peers.RecoverDollCardPrimary(ctx, h.artifact, request.Proof, attribution.EvidenceID, request.Method, request.Credential); err != nil {
		return nil, err
	}
	return nil, nil
}
