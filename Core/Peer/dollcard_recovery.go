package peer

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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

// MigrationRecoveryArtifact is retained separately from the DollCard. Its MAC
// binds the independently held proof to the exact archive snapshot and logical
// identity that export authenticated.
type MigrationRecoveryArtifact struct {
	Version       int       `json:"version"`
	RecoveryID    string    `json:"recovery_id"`
	DollID        string    `json:"doll_id"`
	PrimaryPeerID ID        `json:"primary_peer_id"`
	ArchiveID     string    `json:"archive_id"`
	ProofVerifier []byte    `json:"proof_verifier"`
	CreatedAt     time.Time `json:"created_at"`
	MAC           string    `json:"mac"`
}

func (a MigrationRecoveryArtifact) Validate() error {
	if a.Version != MigrationRecoveryVersion || strings.TrimSpace(a.RecoveryID) == "" || strings.TrimSpace(a.DollID) == "" || !validID(a.PrimaryPeerID) || strings.TrimSpace(a.ArchiveID) == "" || len(a.ProofVerifier) == 0 || a.CreatedAt.IsZero() || len(a.MAC) != sha256.Size*2 {
		return ErrInvalidCredential
	}
	if _, err := hex.DecodeString(a.MAC); err != nil {
		return ErrInvalidCredential
	}
	return nil
}

func (a MigrationRecoveryArtifact) authenticatedBytes() []byte {
	value := struct {
		Version       int       `json:"version"`
		RecoveryID    string    `json:"recovery_id"`
		DollID        string    `json:"doll_id"`
		PrimaryPeerID ID        `json:"primary_peer_id"`
		ArchiveID     string    `json:"archive_id"`
		ProofVerifier []byte    `json:"proof_verifier"`
		CreatedAt     time.Time `json:"created_at"`
	}{a.Version, a.RecoveryID, a.DollID, a.PrimaryPeerID, a.ArchiveID, a.ProofVerifier, a.CreatedAt}
	data, _ := json.Marshal(value)
	return data
}

func BindMigrationRecoveryArtifact(recovery MigrationRecovery, archiveID, proof string) (MigrationRecoveryArtifact, error) {
	if recovery.Validate() != nil || strings.TrimSpace(archiveID) == "" || len(proof) < 24 || !VerifyPassphrase(recovery.ProofVerifier, proof) {
		return MigrationRecoveryArtifact{}, ErrInvalidCredential
	}
	artifact := MigrationRecoveryArtifact{Version: MigrationRecoveryVersion, RecoveryID: recovery.RecoveryID, DollID: recovery.DollID, PrimaryPeerID: recovery.PrimaryPeerID, ArchiveID: archiveID, ProofVerifier: append([]byte(nil), recovery.ProofVerifier...), CreatedAt: recovery.CreatedAt}
	mac := hmac.New(sha256.New, []byte(proof))
	_, _ = mac.Write(artifact.authenticatedBytes())
	artifact.MAC = hex.EncodeToString(mac.Sum(nil))
	return artifact, nil
}

func (a MigrationRecoveryArtifact) Verify(recovery MigrationRecovery, archiveID, proof string) bool {
	if a.Validate() != nil || recovery.Validate() != nil || !VerifyPassphrase(a.ProofVerifier, proof) ||
		a.RecoveryID != recovery.RecoveryID || a.DollID != recovery.DollID || a.PrimaryPeerID != recovery.PrimaryPeerID || a.ArchiveID != archiveID || !hmac.Equal(a.ProofVerifier, recovery.ProofVerifier) {
		return false
	}
	mac := hmac.New(sha256.New, []byte(proof))
	_, _ = mac.Write(a.authenticatedBytes())
	expected, err := hex.DecodeString(a.MAC)
	return err == nil && hmac.Equal(mac.Sum(nil), expected)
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
	CompleteDollCardPrimaryRecovery(context.Context, string, MigrationRecoveryArtifact, string, Binding, PeerCredential, time.Time) error
}

// CreateDollCardRecovery authenticates an export with the current Primary's
// existing credential. recoveryProof is independently retained by the Peer;
// only its salted verifier is portable in the DollCard.
func (s *Service) CreateDollCardRecovery(ctx context.Context, credential, recoveryProof string) (MigrationRecovery, error) {
	if s == nil || len(recoveryProof) < 24 {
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
func (s *Service) RecoverDollCardPrimary(ctx context.Context, artifact MigrationRecoveryArtifact, recoveryProof, evidenceID string, method CredentialMethod, newCredential string) (PeerCredential, error) {
	if s == nil || artifact.Validate() != nil || artifact.DollID != s.dollID || len(recoveryProof) < 24 || strings.TrimSpace(evidenceID) == "" {
		return PeerCredential{}, ErrInvalidCredential
	}
	store, ok := s.store.(migrationRecoveryStore)
	if !ok {
		return PeerCredential{}, ErrInvalidCredential
	}
	now := s.clock().UTC()
	evidence, err := s.store.LoadPeerEvidence(ctx, s.dollID, evidenceID)
	if err != nil || evidence.Method != EvidenceMethodGatewayAccount || evidence.AuthenticatedAt.After(now) || evidence.FreshUntil == nil || !evidence.FreshUntil.After(now) {
		return PeerCredential{}, ErrInsufficientAssurance
	}
	credential := PeerCredential{CredentialID: uuid.NewString(), PeerID: artifact.PrimaryPeerID, Method: method, CreatedAt: now}
	err = nil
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
	binding, err := s.bindingFromEvidence(ctx, BindingRequest{BindingID: uuid.NewString(), PeerID: artifact.PrimaryPeerID, EvidenceID: evidenceID}, "dollcard_recovery:"+artifact.RecoveryID)
	if err = binding.Validate(); err != nil {
		return PeerCredential{}, err
	}
	if err = store.CompleteDollCardPrimaryRecovery(ctx, s.dollID, artifact, recoveryProof, binding, credential, now); err != nil {
		return PeerCredential{}, err
	}
	return credential, nil
}
