package peer

import (
	"context"
	"strings"
	"time"

	"github.com/google/uuid"
)

const MigrationRecoveryVersion = 1

type MigrationRecoveryBinding struct {
	GatewayInstance string `json:"gateway_instance"`
	Transport       string `json:"transport"`
	Namespace       string `json:"namespace"`
	Subject         string `json:"subject"`
	DisplayName     string `json:"display_name,omitempty"`
}

type MigrationRecovery struct {
	Version       int                        `json:"version"`
	RecoveryID    string                     `json:"recovery_id"`
	DollID        string                     `json:"doll_id"`
	PrimaryPeerID ID                         `json:"primary_peer_id"`
	ProofVerifier []byte                     `json:"proof_verifier"`
	Bindings      []MigrationRecoveryBinding `json:"bindings"`
	CreatedAt     time.Time                  `json:"created_at"`
}

func (r MigrationRecovery) Validate() error {
	if r.Version != MigrationRecoveryVersion || strings.TrimSpace(r.RecoveryID) == "" || strings.TrimSpace(r.DollID) == "" || !validID(r.PrimaryPeerID) || len(r.ProofVerifier) == 0 || r.CreatedAt.IsZero() || len(r.Bindings) == 0 {
		return ErrInvalidCredential
	}
	seen := map[string]bool{}
	for _, binding := range r.Bindings {
		key := strings.Join([]string{binding.GatewayInstance, binding.Transport, binding.Namespace, binding.Subject}, "\x00")
		if strings.TrimSpace(binding.GatewayInstance) == "" || strings.TrimSpace(binding.Transport) == "" || strings.TrimSpace(binding.Namespace) == "" || strings.TrimSpace(binding.Subject) == "" || seen[key] {
			return ErrInvalidCredential
		}
		seen[key] = true
	}
	return nil
}

type migrationRecoveryStore interface {
	ConsumeDollCardExportAuthorization(context.Context, string, ID, CredentialAuthorization, time.Time) error
	CompleteDollCardPrimaryRecovery(context.Context, string, MigrationRecovery, string, Binding, PeerCredential, time.Time) error
}

// CreateDollCardRecovery authenticates an export with the current Primary's
// existing credential. recoveryProof is independently retained by the Peer;
// only its salted verifier is portable in the DollCard.
func (s *Service) CreateDollCardRecovery(ctx context.Context, credential, recoveryProof string) (MigrationRecovery, error) {
	if s == nil || len(recoveryProof) < 12 {
		return MigrationRecovery{}, ErrInvalidCredential
	}
	store, ok := s.store.(migrationRecoveryStore)
	if !ok {
		return MigrationRecovery{}, ErrInvalidCredential
	}
	state, err := s.Primary(ctx)
	if err != nil || state.PeerID == "" {
		return MigrationRecovery{}, ErrStalePrimary
	}
	verified, step, err := s.verifyCredential(ctx, state.PeerID, credential)
	if err != nil {
		return MigrationRecovery{}, err
	}
	now := s.clock().UTC()
	auth := CredentialAuthorization{CredentialID: verified.CredentialID, CredentialSecret: verified.Secret, TOTPStep: step, Nonce: uuid.NewString(), ExpiresAt: now.Add(DefaultVerificationTTL)}
	if err = store.ConsumeDollCardExportAuthorization(ctx, s.dollID, state.PeerID, auth, now); err != nil {
		return MigrationRecovery{}, err
	}
	bindings, err := s.Bindings(ctx, state.PeerID)
	if err != nil {
		return MigrationRecovery{}, err
	}
	result := MigrationRecovery{Version: MigrationRecoveryVersion, RecoveryID: uuid.NewString(), DollID: s.dollID, PrimaryPeerID: state.PeerID, CreatedAt: now}
	result.ProofVerifier, err = HashPassphrase(recoveryProof)
	if err != nil {
		return MigrationRecovery{}, err
	}
	for _, binding := range bindings {
		if binding.RevokedAt != nil {
			continue
		}
		result.Bindings = append(result.Bindings, MigrationRecoveryBinding{GatewayInstance: binding.Evidence.GatewayInstance, Transport: binding.Evidence.Transport, Namespace: binding.Claim.Namespace, Subject: binding.Claim.Subject, DisplayName: binding.Claim.DisplayName})
	}
	if err = result.Validate(); err != nil {
		return MigrationRecovery{}, err
	}
	return result, nil
}

// RecoverDollCardPrimary proves continuity without the source Core. It does
// not alter allegiance: the restored Primary Peer ID must already be active.
func (s *Service) RecoverDollCardPrimary(ctx context.Context, recovery MigrationRecovery, recoveryProof string, bindingIndex int, method CredentialMethod, newCredential string) (PeerCredential, error) {
	if s == nil || recovery.Validate() != nil || recovery.DollID != s.dollID || bindingIndex < 0 || bindingIndex >= len(recovery.Bindings) || !VerifyPassphrase(recovery.ProofVerifier, recoveryProof) {
		return PeerCredential{}, ErrInvalidCredential
	}
	store, ok := s.store.(migrationRecoveryStore)
	if !ok {
		return PeerCredential{}, ErrInvalidCredential
	}
	now := s.clock().UTC()
	credential := PeerCredential{CredentialID: uuid.NewString(), PeerID: recovery.PrimaryPeerID, Method: method, CreatedAt: now}
	var err error
	switch method {
	case CredentialPassphrase:
		credential.Secret, err = HashPassphrase(newCredential)
	case CredentialTOTP:
		var seed []byte
		seed, err = NormalizeTOTPSecret(newCredential)
		if err == nil {
			credential.Fingerprint = totpFingerprint(s.credentialKey, seed)
			credential.Secret, err = sealCredential(s.credentialKey, seed)
		}
	default:
		err = ErrInvalidCredential
	}
	if err != nil {
		return PeerCredential{}, err
	}
	portable := recovery.Bindings[bindingIndex]
	binding := Binding{SchemaVersion: SchemaVersion, BindingID: uuid.NewString(), PeerID: recovery.PrimaryPeerID,
		Claim:        Claim{Namespace: portable.Namespace, Subject: portable.Subject, DisplayName: portable.DisplayName},
		Evidence:     TransportEvidence{EvidenceID: GatewayEvidenceID(portable.GatewayInstance, portable.Namespace, portable.Subject), GatewayInstance: portable.GatewayInstance, Transport: portable.Transport, AccountNamespace: portable.Namespace, AccountSubject: portable.Subject, Method: EvidenceMethodGatewayAccount, AuthenticatedAt: recovery.CreatedAt},
		Verification: Verification{Method: "dollcard_recovery", Scope: []string{ScopeConversation}, Assurance: AssuranceAccount, VerifiedAt: now, Provenance: "dollcard-recovery:" + recovery.RecoveryID}}
	if err = binding.Validate(); err != nil {
		return PeerCredential{}, err
	}
	if err = store.CompleteDollCardPrimaryRecovery(ctx, s.dollID, recovery, recoveryProof, binding, credential, now); err != nil {
		return PeerCredential{}, err
	}
	return credential, nil
}
