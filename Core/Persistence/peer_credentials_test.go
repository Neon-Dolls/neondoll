package persistence_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"database/sql"
	"encoding/base32"
	"encoding/binary"
	"errors"
	"fmt"
	peer "github.com/Neon-Dolls/neondoll/Core/Peer"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func attributed(ctx context.Context, e peer.TransportEvidence, id peer.ID, binding string) context.Context {
	a := peer.NewInteractionAttribution(e)
	a.SetInitialRecognized(id, binding)
	return peer.WithInteractionAttribution(ctx, a)
}
func totpCode(seed string, at time.Time) string {
	raw, _ := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(seed)
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], uint64(at.Unix()/30))
	m := hmac.New(sha1.New, raw)
	m.Write(b[:])
	sum := m.Sum(nil)
	off := sum[len(sum)-1] & 15
	return fmt.Sprintf("%06d", (binary.BigEndian.Uint32(sum[off:off+4])&0x7fffffff)%1000000)
}
func credentialFixture(t *testing.T, method peer.CredentialMethod, value string) (interface{ Close() error }, *peer.Service, context.Context, peer.ID, time.Time, string) {
	t.Helper()
	now := time.Unix(1800000000, 0).UTC()
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i + 1)
	}
	path := filepath.Join(t.TempDir(), "core.db")
	store, service := openWithOptions(t, path, "doll", peer.WithClock(func() time.Time { return now }), peer.WithCredentialKey(key))
	e := observeAt(t, service, "gateway", "alice", now)
	identity, _, _, err := service.Recognize(context.Background(), peer.RecognitionRequest{EvidenceID: e.EvidenceID, Provenance: "test"})
	if err != nil {
		t.Fatal(err)
	}
	resolution, _ := service.ResolveEvidenceID(context.Background(), e.EvidenceID)
	ctx := attributed(context.Background(), e, identity.ID, resolution.Binding.BindingID)
	if _, err = service.EnrollCredentialAuthenticated(ctx, method, value, "", ""); err != nil {
		t.Fatal(err)
	}
	return store, service, ctx, identity.ID, now, path
}
func observeAt(t *testing.T, s *peer.Service, gateway, subject string, at time.Time) peer.TransportEvidence {
	t.Helper()
	e, err := s.ObserveGateway(context.Background(), gateway, "telegram", subject, at)
	if err != nil {
		t.Fatal(err)
	}
	return e
}
func TestPassphrasePreparedDecisionConfirmation(t *testing.T) {
	store, service, ctx, id, _, _ := credentialFixture(t, peer.CredentialPassphrase, "a sufficiently long secret")
	defer store.Close()
	decision, err := service.PreparePrimaryDecision(ctx, peer.OperationPrimaryEstablish, "", "")
	if err != nil {
		t.Fatal(err)
	}
	state, err := service.ConfirmPrimaryDecision(ctx, decision.DecisionID, "a sufficiently long secret")
	if err != nil || state.PeerID != id {
		t.Fatalf("state=%+v err=%v", state, err)
	}
	if _, err = service.ConfirmPrimaryDecision(ctx, decision.DecisionID, "a sufficiently long secret"); err == nil {
		t.Fatal("decision replay accepted")
	}
}

func TestPreparedReleaseSurvivesInterveningAffirmation(t *testing.T) {
	store, service, ctx, _, _, _ := credentialFixture(t, peer.CredentialPassphrase, "a sufficiently long secret")
	defer store.Close()
	establish, err := service.PreparePrimaryDecision(ctx, peer.OperationPrimaryEstablish, "", "")
	if err != nil {
		t.Fatal(err)
	}
	state, err := service.ConfirmPrimaryDecision(ctx, establish.DecisionID, "a sufficiently long secret")
	if err != nil {
		t.Fatal(err)
	}
	state, err = service.RequestPrimaryRelease(ctx, state.LastEventID, "test release")
	if err != nil {
		t.Fatal(err)
	}
	releaseRequestID := state.ReleaseRequestEventID
	state, err = service.AffirmPrimaryAuthenticated(ctx, state.LastEventID)
	if err != nil {
		t.Fatal(err)
	}
	if state.ReleaseRequestEventID != releaseRequestID {
		t.Fatalf("release request changed: %+v", state)
	}
	decision, err := service.PreparePrimaryDecision(ctx, peer.OperationPrimaryRelease, "", state.LastEventID)
	if err != nil {
		t.Fatal(err)
	}
	if decision.ReleaseRequestID != releaseRequestID {
		t.Fatalf("decision=%+v", decision)
	}
	state, err = service.ConfirmPrimaryDecision(ctx, decision.DecisionID, "a sufficiently long secret")
	if err != nil || state.PeerID != "" {
		t.Fatalf("state=%+v err=%v", state, err)
	}
}
func TestTOTPPreparedDecisionAndMutationReplay(t *testing.T) {
	seed := "JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP"
	store, service, ctx, id, now, _ := credentialFixture(t, peer.CredentialTOTP, seed)
	defer store.Close()
	decision, err := service.PreparePrimaryDecision(ctx, peer.OperationPrimaryEstablish, "", "")
	if err != nil {
		t.Fatal(err)
	}
	code := totpCode(seed, now)
	state, err := service.ConfirmPrimaryDecision(ctx, decision.DecisionID, code)
	if err != nil || state.PeerID != id {
		t.Fatalf("state=%+v err=%v", state, err)
	}
	if _, err = service.EnrollCredentialAuthenticated(ctx, peer.CredentialPassphrase, "another sufficiently long secret", code, ""); !errors.Is(err, peer.ErrCredentialReplay) {
		t.Fatalf("reused TOTP=%v", err)
	}
}
func TestCredentialChangesRequireProofAndKeepLastActive(t *testing.T) {
	store, service, ctx, id, _, _ := credentialFixture(t, peer.CredentialPassphrase, "first sufficiently long secret")
	defer store.Close()
	if _, err := service.EnrollCredentialAuthenticated(ctx, peer.CredentialPassphrase, "second sufficiently long secret", "", ""); !errors.Is(err, peer.ErrInvalidCredential) {
		t.Fatalf("unproved add=%v", err)
	}
	second, err := service.EnrollCredentialAuthenticated(ctx, peer.CredentialPassphrase, "second sufficiently long secret", "first sufficiently long secret", "")
	if err != nil {
		t.Fatal(err)
	}
	credentials, _ := service.Credentials(ctx, id)
	var first string
	for _, c := range credentials {
		if c.CredentialID != second.CredentialID {
			first = c.CredentialID
		}
	}
	if err = service.RevokeCredentialAuthenticated(ctx, first, "second sufficiently long secret"); err != nil {
		t.Fatal(err)
	}
	if err = service.RevokeCredentialAuthenticated(ctx, second.CredentialID, "second sufficiently long secret"); !errors.Is(err, peer.ErrInvalidCredential) {
		t.Fatalf("last credential=%v", err)
	}
}
func TestInitialBootstrapReusesRecognizedPeerAndNeverReopens(t *testing.T) {
	key := make([]byte, 32)
	store, service := openWithOptions(t, filepath.Join(t.TempDir(), "core.db"), "doll", peer.WithCredentialKey(key))
	defer store.Close()
	e := observe(t, service, "gateway", "bootstrap")
	identity, _, _, err := service.Recognize(context.Background(), peer.RecognitionRequest{EvidenceID: e.EvidenceID, Provenance: "test"})
	if err != nil {
		t.Fatal(err)
	}
	result, err := service.BootstrapPrimary(context.Background(), peer.BootstrapPrimaryRequest{EvidenceID: e.EvidenceID, Passphrase: "a sufficiently long secret"})
	if err != nil || result.PeerID != identity.ID {
		t.Fatalf("result=%+v identity=%+v err=%v", result, identity, err)
	}
	ids, _ := service.Identities(context.Background())
	if len(ids) != 1 {
		t.Fatalf("identities=%d", len(ids))
	}
	if _, err = service.BootstrapPrimary(context.Background(), peer.BootstrapPrimaryRequest{EvidenceID: e.EvidenceID, Passphrase: "another sufficiently long secret"}); !errors.Is(err, peer.ErrStalePrimary) {
		t.Fatalf("reopened=%v", err)
	}
}

func TestPreparedDecisionRejectsDifferentActingBinding(t *testing.T) {
	store, service, ctx, id, _, _ := credentialFixture(t, peer.CredentialPassphrase, "a sufficiently long secret")
	defer store.Close()
	decision, err := service.PreparePrimaryDecision(ctx, peer.OperationPrimaryEstablish, "", "")
	if err != nil {
		t.Fatal(err)
	}
	e := observeAt(t, service, "other-gateway", "alice-2", time.Now().UTC())
	wrong := attributed(context.Background(), e, id, "other-binding")
	if _, err = service.ConfirmPrimaryDecision(wrong, decision.DecisionID, "a sufficiently long secret"); !errors.Is(err, peer.ErrInsufficientAssurance) {
		t.Fatalf("mismatch=%v", err)
	}
	state, _ := service.Primary(context.Background())
	if state.Revision != 0 {
		t.Fatalf("state=%+v", state)
	}
}

func TestCredentialMutationFailureDoesNotConsumeTOTPProof(t *testing.T) {
	seed := "JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP"
	store, service, ctx, _, now, path := credentialFixture(t, peer.CredentialTOTP, seed)
	defer store.Close()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(`CREATE TRIGGER reject_credential_insert BEFORE INSERT ON peer_credentials BEGIN SELECT RAISE(FAIL,'injected'); END`); err != nil {
		t.Fatal(err)
	}
	code := totpCode(seed, now)
	if _, err = service.EnrollCredentialAuthenticated(ctx, peer.CredentialPassphrase, "another sufficiently long secret", code, ""); err == nil {
		t.Fatal("expected failure")
	}
	if _, err = db.Exec(`DROP TRIGGER reject_credential_insert`); err != nil {
		t.Fatal(err)
	}
	if _, err = service.EnrollCredentialAuthenticated(ctx, peer.CredentialPassphrase, "another sufficiently long secret", code, ""); err != nil {
		t.Fatalf("proof consumed on rollback: %v", err)
	}
}
