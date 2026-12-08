package peer

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
)

type credentialStore interface {
	CreatePeerCredential(context.Context, string, PeerCredential) error
	LoadPeerCredential(context.Context, string, string) (PeerCredential, error)
	ListPeerCredentials(context.Context, string, ID) ([]PeerCredential, error)
	RevokePeerCredential(context.Context, string, string, time.Time) (bool, error)
	ConsumeVerifiedPrimaryEvent(context.Context, string, PrimaryEvent, string, CredentialAuthorization) (PrimaryState, error)
	PeerCredentialRateLimit(context.Context, string, ID, time.Time) (bool, error)
	RecordPeerCredentialFailure(context.Context, string, ID, time.Time) error
	ClearPeerCredentialFailures(context.Context, string, ID) error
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
	CreatedAt    time.Time        `json:"created_at"`
	RevokedAt    *time.Time       `json:"revoked_at,omitempty"`
	LastTOTPStep int64            `json:"last_totp_step,omitempty"`
}

type ProtectedOperation string

const (
	OperationPrimaryEstablish ProtectedOperation = "primary.establish"
	OperationPrimaryRelease   ProtectedOperation = "primary.release"
	OperationPrimaryTransfer  ProtectedOperation = "primary.transfer"
)

type VerificationRequest struct {
	Operation                                                                   ProtectedOperation
	PeerID, TargetPeerID                                                        ID
	BindingID, EvidenceID, ExpectedEventID, ReleaseRequestID, Nonce, Credential string
	ExpiresAt                                                                   time.Time
}

func (s *Service) ExecuteProtectedPrimary(ctx context.Context, request VerificationRequest) (PrimaryState, error) {
	if s == nil || request.Credential == "" || request.Operation == "" {
		return PrimaryState{}, ErrInvalidCredential
	}
	attribution, ok := InteractionAttributionFromContext(ctx)
	if !ok {
		return PrimaryState{}, ErrInsufficientAssurance
	}
	snapshot := attribution.Snapshot()
	if snapshot.PeerID != request.PeerID || snapshot.BindingID == "" || snapshot.EvidenceID == "" {
		return PrimaryState{}, ErrInsufficientAssurance
	}
	resolution, err := s.ResolveEvidenceID(ctx, snapshot.EvidenceID)
	if err != nil || resolution.Status != ResolutionVerified || resolution.PeerID != request.PeerID || resolution.Binding == nil || resolution.Binding.BindingID != snapshot.BindingID || !resolution.Evidence.AuthenticatedAt.Equal(snapshot.AuthenticatedAt) {
		return PrimaryState{}, ErrInsufficientAssurance
	}
	state, err := s.Primary(ctx)
	if err != nil {
		return PrimaryState{}, err
	}
	if state.LastEventID != request.ExpectedEventID {
		return PrimaryState{}, ErrStalePrimary
	}
	credential, step, err := s.verifyCredential(ctx, request.PeerID, request.Credential)
	if err != nil {
		return PrimaryState{}, err
	}
	if request.Nonce == "" {
		request.Nonce = uuid.NewString()
	}
	now := s.clock().UTC()
	if request.ExpiresAt.IsZero() {
		request.ExpiresAt = now.Add(DefaultVerificationTTL)
	}
	if !request.ExpiresAt.After(now) {
		return PrimaryState{}, ErrInvalidCredential
	}
	var event PrimaryEvent
	switch request.Operation {
	case OperationPrimaryEstablish:
		if state.PeerID != "" || request.TargetPeerID != "" {
			return PrimaryState{}, ErrInvalidRelationship
		}
		event = s.newPrimaryEvent(PrimaryEstablish, ActorPeer, request.PeerID, request.PeerID, "", AssuranceReverified, "peer-credential:"+credential.CredentialID)
	case OperationPrimaryRelease:
		if state.PeerID != request.PeerID || !state.ReleaseRequested || request.ReleaseRequestID != state.LastEventID {
			return PrimaryState{}, ErrInvalidRelationship
		}
		event = s.newPrimaryEvent(PrimaryReleaseGrant, ActorPeer, request.PeerID, request.PeerID, "", AssuranceReverified, "peer-credential:"+credential.CredentialID)
	case OperationPrimaryTransfer:
		if state.PeerID != request.PeerID || !validID(request.TargetPeerID) || request.TargetPeerID == request.PeerID {
			return PrimaryState{}, ErrInvalidRelationship
		}
		targetCredentials, listErr := s.Credentials(ctx, request.TargetPeerID)
		if listErr != nil {
			return PrimaryState{}, listErr
		}
		active := false
		for _, c := range targetCredentials {
			if c.RevokedAt == nil {
				active = true
				break
			}
		}
		if !active {
			return PrimaryState{}, ErrInvalidCredential
		}
		event = s.newPrimaryEvent(PrimaryTransfer, ActorPeer, request.PeerID, request.PeerID, request.TargetPeerID, AssuranceReverified, "peer-credential:"+credential.CredentialID)
	default:
		return PrimaryState{}, ErrInvalidCredential
	}
	store := s.store.(credentialStore)
	return store.ConsumeVerifiedPrimaryEvent(ctx, s.dollID, event, request.ExpectedEventID, CredentialAuthorization{CredentialID: credential.CredentialID, CredentialSecret: credential.Secret, TOTPStep: step, Nonce: request.Nonce, Operation: request.Operation, TargetPeerID: request.TargetPeerID, ExpectedEventID: request.ExpectedEventID, ReleaseRequestID: request.ReleaseRequestID, BindingID: snapshot.BindingID, EvidenceID: snapshot.EvidenceID, AuthenticatedAt: snapshot.AuthenticatedAt, ExpiresAt: request.ExpiresAt})
}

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
	actor := VerifiedPrimaryActor{AuthenticatedPeerID: snapshot.PeerID, LogicalPeerID: snapshot.PeerID, Assurance: AssuranceAccount, Provenance: "authenticated-evidence:" + snapshot.EvidenceID}
	return s.AffirmPrimary(ctx, actor, expected)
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

func (s *Service) EnrollPassphrase(ctx context.Context, id ID, passphrase string) (PeerCredential, error) {
	store, ok := s.store.(credentialStore)
	if !ok {
		return PeerCredential{}, ErrInvalidCredential
	}
	if _, err := s.Identity(ctx, id); err != nil {
		return PeerCredential{}, err
	}
	secret, err := HashPassphrase(passphrase)
	if err != nil {
		return PeerCredential{}, err
	}
	v := PeerCredential{CredentialID: uuid.NewString(), PeerID: id, Method: CredentialPassphrase, Secret: secret, CreatedAt: s.clock().UTC()}
	if err = store.CreatePeerCredential(ctx, s.dollID, v); err != nil {
		return PeerCredential{}, err
	}
	v.Secret = nil
	return v, nil
}

func (s *Service) EnrollTOTP(ctx context.Context, id ID, secret string) (PeerCredential, error) {
	store, ok := s.store.(credentialStore)
	if !ok || len(s.credentialKey) != 32 {
		return PeerCredential{}, ErrInvalidCredential
	}
	if _, err := s.Identity(ctx, id); err != nil {
		return PeerCredential{}, err
	}
	seed, err := NormalizeTOTPSecret(secret)
	if err != nil {
		return PeerCredential{}, err
	}
	sealed, err := sealCredential(s.credentialKey, seed)
	if err != nil {
		return PeerCredential{}, err
	}
	v := PeerCredential{CredentialID: uuid.NewString(), PeerID: id, Method: CredentialTOTP, Secret: sealed, CreatedAt: s.clock().UTC()}
	if err = store.CreatePeerCredential(ctx, s.dollID, v); err != nil {
		return PeerCredential{}, err
	}
	v.Secret = nil
	return v, nil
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

func (s *Service) RevokeCredential(ctx context.Context, id string) error {
	store, ok := s.store.(credentialStore)
	if !ok {
		return ErrInvalidCredential
	}
	changed, err := store.RevokePeerCredential(ctx, s.dollID, id, s.clock())
	if err != nil {
		return err
	}
	if !changed {
		return ErrIdentityNotFound
	}
	return nil
}

func (s *Service) RevokeCredentialAuthenticated(ctx context.Context, targetID, proof string) error {
	attribution, ok := InteractionAttributionFromContext(ctx)
	if !ok {
		return ErrInsufficientAssurance
	}
	snapshot := attribution.Snapshot()
	resolution, err := s.ResolveEvidenceID(ctx, snapshot.EvidenceID)
	if err != nil || resolution.Status != ResolutionVerified || resolution.PeerID != snapshot.PeerID || resolution.Binding == nil || resolution.Binding.BindingID != snapshot.BindingID || !resolution.Evidence.AuthenticatedAt.Equal(snapshot.AuthenticatedAt) {
		return ErrInsufficientAssurance
	}
	store := s.store.(credentialStore)
	target, err := store.LoadPeerCredential(ctx, s.dollID, targetID)
	if err != nil {
		return err
	}
	if target.PeerID != snapshot.PeerID || target.RevokedAt != nil {
		return ErrInvalidCredential
	}
	verified, _, err := s.verifyCredential(ctx, snapshot.PeerID, proof)
	if err != nil {
		return err
	}
	if verified.CredentialID == targetID {
		active, loadErr := store.ListPeerCredentials(ctx, s.dollID, snapshot.PeerID)
		if loadErr != nil {
			return loadErr
		}
		remaining := 0
		for _, item := range active {
			if item.RevokedAt == nil && item.CredentialID != targetID {
				remaining++
			}
		}
		if remaining == 0 {
			return ErrInvalidCredential
		}
	}
	return s.RevokeCredential(ctx, targetID)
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
				if step, valid := VerifyTOTP(seed, value, now, v.LastTOTPStep); valid {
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
