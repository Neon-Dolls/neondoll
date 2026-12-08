package persistence_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base32"
	"encoding/binary"
	"fmt"
	peer "github.com/Neon-Dolls/neondoll/Core/Peer"
	"path/filepath"
	"testing"
	"time"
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

func TestCredentialProtectedPrimaryAtomicAndTOTPReplay(t *testing.T) {
	now := time.Unix(1800000000, 0).UTC()
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i + 1)
	}
	store, service := openWithOptions(t, filepath.Join(t.TempDir(), "core.db"), "doll", peer.WithClock(func() time.Time { return now }), peer.WithCredentialKey(key))
	defer store.Close()
	evidence, err := service.ObserveGateway(context.Background(), "gateway", "telegram", "alice", now)
	if err != nil {
		t.Fatal(err)
	}
	identity, rel, _, err := service.Recognize(context.Background(), peer.RecognitionRequest{EvidenceID: evidence.EvidenceID, DisplayName: "Alice", Provenance: "test"})
	if err != nil {
		t.Fatal(err)
	}
	resolution, err := service.ResolveEvidenceID(context.Background(), evidence.EvidenceID)
	if err != nil || resolution.Binding == nil {
		t.Fatal(err)
	}
	seed := "JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP"
	if _, err = service.EnrollTOTP(context.Background(), identity.ID, seed); err != nil {
		t.Fatal(err)
	}
	ctx := attributed(context.Background(), evidence, identity.ID, resolution.Binding.BindingID)
	code := totpCode(seed, now)
	state, err := service.ExecuteProtectedPrimary(ctx, peer.VerificationRequest{Operation: peer.OperationPrimaryEstablish, PeerID: identity.ID, ExpectedEventID: "", Credential: code, Nonce: "n1"})
	if err != nil || state.PeerID != identity.ID {
		t.Fatalf("state=%+v err=%v rel=%+v", state, err, rel)
	}
	state, err = service.RequestPrimaryRelease(context.Background(), state.LastEventID, "test")
	if err != nil {
		t.Fatal(err)
	}
	// The accepted time step cannot authorize another operation.
	_, err = service.ExecuteProtectedPrimary(ctx, peer.VerificationRequest{Operation: peer.OperationPrimaryRelease, PeerID: identity.ID, ExpectedEventID: state.LastEventID, ReleaseRequestID: state.LastEventID, Credential: code, Nonce: "n2"})
	if err == nil {
		t.Fatal("reused TOTP accepted")
	}
}

func TestPassphraseCredentialIsHashedAndRedactedFromListing(t *testing.T) {
	key := make([]byte, 32)
	store, service := openWithOptions(t, filepath.Join(t.TempDir(), "core.db"), "doll", peer.WithCredentialKey(key))
	defer store.Close()
	id, _ := recognizePrimaryCandidate(t, service, "alice")
	value, err := service.EnrollPassphrase(context.Background(), id, "a sufficiently long secret")
	if err != nil {
		t.Fatal(err)
	}
	if len(value.Secret) != 0 {
		t.Fatal("enrollment leaked verifier")
	}
	values, err := service.Credentials(context.Background(), id)
	if err != nil || len(values) != 1 || len(values[0].Secret) != 0 {
		t.Fatalf("values=%+v err=%v", values, err)
	}
}

func TestInitialPrimaryBootstrapIsAtomicAndOneTime(t *testing.T) {
	key := make([]byte, 32)
	store, service := openWithOptions(t, filepath.Join(t.TempDir(), "core.db"), "doll", peer.WithCredentialKey(key))
	defer store.Close()
	e := observe(t, service, "gateway", "bootstrap-account")
	result, err := service.BootstrapPrimary(context.Background(), peer.BootstrapPrimaryRequest{EvidenceID: e.EvidenceID, DisplayName: "Initial peer", Description: "Our initial relationship.", Passphrase: "a sufficiently long secret", Provenance: "installation"})
	if err != nil || result.State.PeerID != result.PeerID {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	if _, err = service.BootstrapPrimary(context.Background(), peer.BootstrapPrimaryRequest{EvidenceID: e.EvidenceID, Passphrase: "another sufficiently long secret"}); err == nil {
		t.Fatal("bootstrap reopened")
	}
	state, err := service.Primary(context.Background())
	if err != nil || state.PeerID != result.PeerID || state.Revision != 1 {
		t.Fatalf("state=%+v err=%v", state, err)
	}
}
