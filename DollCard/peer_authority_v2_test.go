package dollcard

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	peer "github.com/Neon-Dolls/neondoll/Core/Peer"
	persistence "github.com/Neon-Dolls/neondoll/Core/Persistence"
	"github.com/Neon-Dolls/neondoll/DollState"
)

type snapshotStore struct {
	state persistence.PortablePeerAuthorityState
}

func (s snapshotStore) ExportPortablePeerAuthorityState(context.Context, string) (persistence.PortablePeerAuthorityState, error) {
	return s.state, nil
}
func (snapshotStore) ImportPortablePeerAuthorityState(context.Context, string, string, persistence.PortablePeerAuthorityState, []byte) error {
	return errors.New("not supported")
}

func TestPeerAuthorityV2RealArchiveRoundTripQuarantinesTrustBoundState(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC)
	dollID := "doll-m103"
	primary := peer.ID("11111111-1111-4111-8111-111111111111")
	ordinary := peer.ID("22222222-2222-4222-8222-222222222222")
	evidence := peer.TransportEvidence{EvidenceID: "evidence-1", GatewayInstance: "gateway-a", Transport: "gateway", AccountNamespace: "telegram", AccountSubject: "42", Method: peer.EvidenceMethodGatewayAccount, AuthenticatedAt: now}
	binding := peer.Binding{SchemaVersion: 1, BindingID: "binding-1", PeerID: primary, Claim: peer.Claim{Namespace: "telegram", Subject: "42", DisplayName: "Ada"}, Evidence: evidence, Verification: peer.Verification{Method: peer.VerificationMethodRecognition, Scope: []string{peer.ScopeConversation}, Assurance: peer.AssuranceAccount, VerifiedAt: now, Provenance: "source-core"}}
	relationship := persistence.PortableRelationship{Relationship: peer.Relationship{PeerID: primary, StateRevision: 2, RecognizedAt: now, Provenance: "doll-recognition"}, Description: &peer.RelationshipDescription{SchemaVersion: 1, PeerID: primary, Revision: 1, Content: "A trusted collaborator.", UpdatedAt: now, AuthoredBy: "doll", Provenance: "interaction"}}
	establish := peer.PrimaryEvent{SchemaVersion: 1, EventID: "primary-1", Type: peer.PrimaryEstablish, At: now, TieBreaker: "a", ActorKind: peer.ActorPeer, ActorPeerID: primary, PeerID: primary, Assurance: peer.AssuranceReverified, Provenance: "verified-source"}
	expired := now.Add(time.Hour)
	decision := peer.AuthorityDecision{SchemaVersion: 1, DecisionID: "decision-1", IssuerPeerID: primary, IssuerRoleAtIssue: peer.IssuerPrimaryPeer, Subject: peer.AuthoritySubject{DollID: dollID}, Action: peer.ActionScope{Capability: "core.communication", Operation: "send_text", Resource: string(ordinary)}, Effect: peer.EffectAllow, Use: peer.GrantReusable, IssuedAt: now, ExpiresAt: &expired, TieBreaker: "a", Provenance: "verified-source", Assurance: peer.AssuranceReverified}
	oneTime := peer.AuthorityDecision{SchemaVersion: 1, DecisionID: "one-time-1", IssuerPeerID: primary, IssuerRoleAtIssue: peer.IssuerPrimaryPeer, Subject: peer.AuthoritySubject{DollID: dollID}, Action: peer.ActionScope{Capability: "core.test", Operation: "once"}, Effect: peer.EffectAllow, Use: peer.GrantOneTime, CorrelationID: "request-1", IssuedAt: now, TieBreaker: "b", Provenance: "permission", Assurance: peer.AssuranceAccount}
	consumption := peer.ApprovalConsumption{SchemaVersion: 1, ConsumptionID: "consume-1", DecisionID: "one-time-1", CorrelationID: "request-1", AttemptID: "attempt-1", ConsumedAt: now, Provenance: "source-dispatch"}
	state := persistence.PortablePeerAuthorityState{Identities: []peer.Identity{{SchemaVersion: 1, ID: primary, CreatedAt: now}, {SchemaVersion: 1, ID: ordinary, CreatedAt: now}}, Relationships: []persistence.PortableRelationship{relationship}, PrimaryEvents: []peer.PrimaryEvent{establish}, Bindings: []peer.Binding{binding}, Evidence: []peer.TransportEvidence{evidence}, Credentials: []persistence.PortableCredential{{CredentialID: "credential-1", PeerID: primary, Method: peer.CredentialPassphrase, CreatedAt: now}}, AuthorityDecisions: []peer.AuthorityDecision{decision, oneTime}, ApprovalConsumptions: []peer.ApprovalConsumption{consumption}, AuthorityHighWater: now.Add(2 * time.Hour), Secrets: dollstate.Secrets{Items: []dollstate.SecretItem{{Key: "known-name", Value: "portable-value", Source: "doll"}}}, LegacyOwner: []dollstate.Provenance{{Kind: "legacy_owner", Source: "v1", Content: "Owner text"}}, LegacyAuth: dollstate.Auth{Token: "legacy-token"}}
	var card bytes.Buffer
	report, err := EncodePeerAuthorityV2(ctx, dollID, snapshotStore{state}, &card, DefaultImportBounds())
	if err != nil {
		t.Fatal(err)
	}
	if len(report.RequiresVerification) == 0 || len(report.RequiresDestinationSetup) != 1 {
		t.Fatalf("unexpected export report: %+v", report)
	}
	cardPath := filepath.Join(t.TempDir(), "migration.dollcard")
	if err = os.WriteFile(cardPath, card.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(cardPath)
	if err != nil {
		t.Fatal(err)
	}
	info, err := file.Stat()
	if err != nil {
		t.Fatal(err)
	}
	archive, err := ReadArchive(file, info.Size(), DefaultImportBounds())
	file.Close()
	if err != nil {
		t.Fatal(err)
	}
	if archive.Index.Coverage == nil || archive.Index.Coverage.Mode != CoveragePartial {
		t.Fatal("M10.3 card must remain explicitly partial")
	}
	db := filepath.Join(t.TempDir(), "destination.sqlite")
	raw, err := persistence.NewStore(db)
	if err != nil {
		t.Fatal(err)
	}
	store := raw.(interface {
		persistence.Store
		PeerAuthorityStore
	})
	base := dollstate.NewDollState()
	base.Identity = dollstate.Identity{DollID: dollID, CanonicalName: "Restored"}
	if err = store.SaveDoll(ctx, &base); err != nil {
		t.Fatal(err)
	}
	if _, err = RestorePeerAuthorityV2(ctx, archive, store); err != nil {
		t.Fatal(err)
	}
	if _, err = RestorePeerAuthorityV2(ctx, archive, store); err != nil {
		t.Fatalf("repeat import must be idempotent: %v", err)
	}
	restored, err := store.LoadDoll(ctx, dollID)
	if err != nil {
		t.Fatal(err)
	}
	if got := restored.Secrets.Items[0].Value; got != "portable-value" {
		t.Fatalf("secret=%q", got)
	}
	primaryState, err := store.(interface {
		LoadPrimaryState(context.Context, string) (peer.PrimaryState, error)
	}).LoadPrimaryState(ctx, dollID)
	if err != nil || primaryState.PeerID != primary {
		t.Fatalf("primary=%+v err=%v", primaryState, err)
	}
	if got, err := store.(interface {
		ListAuthorityDecisions(context.Context, string) ([]peer.AuthorityDecision, error)
	}).ListAuthorityDecisions(ctx, dollID); err != nil || len(got) != 0 {
		t.Fatalf("unverified authority became live: %v %+v", err, got)
	}
	if got, err := store.(interface {
		ListPeerBindings(context.Context, string, peer.ID) ([]peer.Binding, error)
	}).ListPeerBindings(ctx, dollID, primary); err != nil || len(got) != 0 {
		t.Fatalf("unverified binding became live: %v %+v", err, got)
	}
	if err = store.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err = persistence.NewStore(db)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	store = raw.(interface {
		persistence.Store
		PeerAuthorityStore
	})
	primaryState, err = store.(interface {
		LoadPrimaryState(context.Context, string) (peer.PrimaryState, error)
	}).LoadPrimaryState(ctx, dollID)
	if err != nil || primaryState.PeerID != primary {
		t.Fatalf("restart primary=%+v err=%v", primaryState, err)
	}
	altered := state
	altered.Secrets.Items = []dollstate.SecretItem{{Key: "known-name", Value: "conflict"}}
	var other bytes.Buffer
	if _, err = EncodePeerAuthorityV2(ctx, dollID, snapshotStore{altered}, &other, DefaultImportBounds()); err != nil {
		t.Fatal(err)
	}
	otherArchive, _ := ReadArchiveBytes(other.Bytes(), DefaultImportBounds())
	if _, err = RestorePeerAuthorityV2(ctx, otherArchive, store); !errors.Is(err, persistence.ErrRestoreConflict) {
		t.Fatalf("conflicting import=%v", err)
	}
}
