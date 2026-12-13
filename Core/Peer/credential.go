package peer

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"errors"
	"time"

	"github.com/google/uuid"
)

type credentialStore interface {
	LoadPeerCredential(context.Context, string, string) (PeerCredential, error)
	ListPeerCredentials(context.Context, string, ID) ([]PeerCredential, error)
	PeerCredentialRateLimit(context.Context, string, ID, time.Time) (bool, error)
	RecordPeerCredentialFailure(context.Context, string, ID, time.Time) error
	ClearPeerCredentialFailures(context.Context, string, ID) error
	MutatePeerCredential(context.Context, string, CredentialMutation) (PeerCredential, error)
}
type CredentialMethod string

const (
	CredentialPassphrase   CredentialMethod = "passphrase"
	CredentialTOTP         CredentialMethod = "totp"
	DefaultVerificationTTL                  = 2 * time.Minute
)

var (
	ErrInvalidCredential       = errors.New("peer: invalid credential")
	ErrCredentialReplay        = errors.New("peer: credential replay")
	ErrVerificationRateLimited = errors.New("peer: verification rate limited")
)

type PeerCredential struct {
	CredentialID string           `json:"credential_id"`
	PeerID       ID               `json:"peer_id"`
	Method       CredentialMethod `json:"method"`
	Secret       []byte           `json:"-"` // Argon2 encoding or encrypted TOTP seed.
	Fingerprint  []byte           `json:"-"` // Keyed identity for replay-safe TOTP reenrollment checks.
	CreatedAt    time.Time        `json:"created_at"`
	RevokedAt    *time.Time       `json:"revoked_at,omitempty"`
	LastTOTPStep int64            `json:"last_totp_step,omitempty"`
}

type ProtectedOperation string

const (
	OperationPrimaryEstablish ProtectedOperation = "primary.establish"
	OperationPrimaryRelease   ProtectedOperation = "primary.release"
	OperationPrimaryTransfer  ProtectedOperation = "primary.transfer"
	OperationDelegationGrant  ProtectedOperation = "authority.delegation.grant"
	OperationDelegationRevoke ProtectedOperation = "authority.delegation.revoke"
)

func (s *Service) AffirmPrimaryAuthenticated(ctx context.Context, expected string) (PrimaryState, error) {
	attribution, ok := InteractionAttributionFromContext(ctx)
	if !ok {
		return PrimaryState{}, ErrInsufficientAssurance
	}
	snapshot := attribution.Snapshot()
	resolution, err := s.ResolveEvidenceID(ctx, snapshot.EvidenceID)
	if err != nil || resolution.Status != ResolutionVerified || resolution.PeerID != snapshot.PeerID || resolution.Binding == nil || resolution.Binding.BindingID != snapshot.BindingID || !resolution.Evidence.AuthenticatedAt.Equal(snapshot.AuthenticatedAt) {
		return PrimaryState{}, ErrInsufficientAssurance
	}
	state, err := s.Primary(ctx)
	if err != nil {
		return PrimaryState{}, err
	}
	if state.PeerID != snapshot.PeerID {
		return PrimaryState{}, ErrInvalidRelationship
	}
	event := s.newPrimaryEvent(PrimaryAffirm, ActorPeer, snapshot.PeerID, snapshot.PeerID, "", AssuranceAccount, "authenticated-evidence:"+snapshot.EvidenceID)
	return s.store.ApplyPrimaryEvent(ctx, s.dollID, event, expected)
}

// CredentialAuthorization is constructed only after Core verifies the
// conversational credential. Persistence revalidates this exact snapshot and
// consumes it atomically with the protected allegiance transition.
type CredentialAuthorization struct {
	CredentialID               string
	CredentialSecret           []byte
	TOTPStep                   int64
	Nonce                      string
	Operation                  ProtectedOperation
	TargetPeerID               ID
	ExpectedEventID            string
	ReleaseRequestID           string
	BindingID, EvidenceID      string
	AuthenticatedAt, ExpiresAt time.Time
}

type CredentialMutation struct {
	PeerID                ID
	BindingID, EvidenceID string
	AuthenticatedAt       time.Time
	Add                   *PeerCredential
	RevokeCredentialID    string
	Proof                 *CredentialAuthorization
	At                    time.Time
}

func (s *Service) EnrollCredentialAuthenticated(ctx context.Context, method CredentialMethod, value, proof, replaceID string) (PeerCredential, error) {
	snapshot, err := s.authenticatedCredentialActor(ctx)
	if err != nil {
		return PeerCredential{}, err
	}
	now := s.clock().UTC()
	next := PeerCredential{CredentialID: uuid.NewString(), PeerID: snapshot.PeerID, Method: method, CreatedAt: now}
	switch method {
	case CredentialPassphrase:
		next.Secret, err = HashPassphrase(value)
	case CredentialTOTP:
		var seed []byte
		seed, err = NormalizeTOTPSecret(value)
		if err == nil {
			next.Fingerprint = totpFingerprint(s.credentialKey, seed)
			next.Secret, err = sealCredential(s.credentialKey, seed)
		}
	default:
		err = ErrInvalidCredential
	}
	if err != nil {
		return PeerCredential{}, err
	}
	mutation := CredentialMutation{PeerID: snapshot.PeerID, BindingID: snapshot.BindingID, EvidenceID: snapshot.EvidenceID, AuthenticatedAt: snapshot.AuthenticatedAt, Add: &next, RevokeCredentialID: replaceID, At: now}
	if proof != "" {
		verified, step, e := s.verifyCredential(ctx, snapshot.PeerID, proof)
		if e != nil {
			return PeerCredential{}, e
		}
		mutation.Proof = &CredentialAuthorization{CredentialID: verified.CredentialID, CredentialSecret: verified.Secret, TOTPStep: step, Nonce: uuid.NewString(), BindingID: snapshot.BindingID, EvidenceID: snapshot.EvidenceID, AuthenticatedAt: snapshot.AuthenticatedAt, ExpiresAt: now.Add(DefaultVerificationTTL)}
	}
	result, err := s.store.(credentialStore).MutatePeerCredential(ctx, s.dollID, mutation)
	result.Secret = nil
	return result, err
}

func totpFingerprint(key, seed []byte) []byte {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte("neondoll-peer-totp-seed-v1\x00"))
	_, _ = mac.Write(seed)
	return mac.Sum(nil)
}

func (s *Service) Credentials(ctx context.Context, id ID) ([]PeerCredential, error) {
	store, ok := s.store.(credentialStore)
	if !ok {
		return nil, ErrInvalidCredential
	}
	values, err := store.ListPeerCredentials(ctx, s.dollID, id)
	for i := range values {
		values[i].Secret = nil
	}
	return values, err
}

func (s *Service) RevokeCredentialAuthenticated(ctx context.Context, targetID, proof string) error {
	snapshot, err := s.authenticatedCredentialActor(ctx)
	if err != nil {
		return err
	}
	verified, step, err := s.verifyCredential(ctx, snapshot.PeerID, proof)
	if err != nil {
		return err
	}
	now := s.clock().UTC()
	_, err = s.store.(credentialStore).MutatePeerCredential(ctx, s.dollID, CredentialMutation{PeerID: snapshot.PeerID, BindingID: snapshot.BindingID, EvidenceID: snapshot.EvidenceID, AuthenticatedAt: snapshot.AuthenticatedAt, RevokeCredentialID: targetID, At: now, Proof: &CredentialAuthorization{CredentialID: verified.CredentialID, CredentialSecret: verified.Secret, TOTPStep: step, Nonce: uuid.NewString(), BindingID: snapshot.BindingID, EvidenceID: snapshot.EvidenceID, AuthenticatedAt: snapshot.AuthenticatedAt, ExpiresAt: now.Add(DefaultVerificationTTL)}})
	return err
}

func (s *Service) authenticatedCredentialActor(ctx context.Context) (InteractionAttributionSnapshot, error) {
	attribution, ok := InteractionAttributionFromContext(ctx)
	if !ok {
		return InteractionAttributionSnapshot{}, ErrInsufficientAssurance
	}
	snapshot := attribution.Snapshot()
	resolution, err := s.ResolveEvidenceID(ctx, snapshot.EvidenceID)
	if err != nil || resolution.Status != ResolutionVerified || resolution.PeerID != snapshot.PeerID || resolution.Binding == nil || resolution.Binding.BindingID != snapshot.BindingID || !resolution.Evidence.AuthenticatedAt.Equal(snapshot.AuthenticatedAt) {
		return InteractionAttributionSnapshot{}, ErrInsufficientAssurance
	}
	return snapshot, nil
}

func (s *Service) verifyCredential(ctx context.Context, id ID, value string) (PeerCredential, int64, error) {
	store, ok := s.store.(credentialStore)
	if !ok {
		return PeerCredential{}, 0, ErrInvalidCredential
	}
	values, err := store.ListPeerCredentials(ctx, s.dollID, id)
	if err != nil {
		return PeerCredential{}, 0, err
	}
	now := s.clock()
	allowed, err := store.PeerCredentialRateLimit(ctx, s.dollID, id, now)
	if err != nil {
		return PeerCredential{}, 0, err
	}
	if !allowed {
		return PeerCredential{}, 0, ErrVerificationRateLimited
	}
	for _, v := range values {
		if v.RevokedAt != nil {
			continue
		}
		switch v.Method {
		case CredentialPassphrase:
			if VerifyPassphrase(v.Secret, value) {
				if err = store.ClearPeerCredentialFailures(ctx, s.dollID, id); err != nil {
					return PeerCredential{}, 0, err
				}
				return v, 0, nil
			}
		case CredentialTOTP:
			seed, e := openCredential(s.credentialKey, v.Secret)
			if e == nil {
				if step, valid := VerifyTOTP(seed, value, now, -1); valid {
					if step <= v.LastTOTPStep {
						return PeerCredential{}, 0, ErrCredentialReplay
					}
					if err = store.ClearPeerCredentialFailures(ctx, s.dollID, id); err != nil {
						return PeerCredential{}, 0, err
					}
					return v, step, nil
				}
			}
		}
	}
	if err = store.RecordPeerCredentialFailure(ctx, s.dollID, id, now); err != nil {
		return PeerCredential{}, 0, err
	}
	return PeerCredential{}, 0, ErrInvalidCredential
}
