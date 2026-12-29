package dollcard

import (
	"bytes"
	"context"
	"encoding/json"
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
	nonExpiring := peer.AuthorityDecision{SchemaVersion: 1, DecisionID: "decision-non-expiring", IssuerPeerID: primary, IssuerRoleAtIssue: peer.IssuerPrimaryPeer, Subject: peer.AuthoritySubject{DollID: dollID}, Action: peer.ActionScope{Capability: "test.echo", Operation: "run"}, Effect: peer.EffectAllow, Use: peer.GrantReusable, IssuedAt: now, TieBreaker: "b", Provenance: "verified-source", Assurance: peer.AssuranceReverified}
	oneTime := peer.AuthorityDecision{SchemaVersion: 1, DecisionID: "one-time-1", IssuerPeerID: primary, IssuerRoleAtIssue: peer.IssuerPrimaryPeer, Subject: peer.AuthoritySubject{DollID: dollID}, Action: peer.ActionScope{Capability: "core.test", Operation: "once"}, Effect: peer.EffectAllow, Use: peer.GrantOneTime, CorrelationID: "request-1", IssuedAt: now, TieBreaker: "b", Provenance: "permission", Assurance: peer.AssuranceAccount}
	consumption := peer.ApprovalConsumption{SchemaVersion: 1, ConsumptionID: "consume-1", DecisionID: "one-time-1", CorrelationID: "request-1", AttemptID: "attempt-1", ConsumedAt: now, Provenance: "source-dispatch"}
	state := persistence.PortablePeerAuthorityState{Identities: []peer.Identity{{SchemaVersion: 1, ID: primary, CreatedAt: now}, {SchemaVersion: 1, ID: ordinary, CreatedAt: now}}, Relationships: []persistence.PortableRelationship{relationship}, PrimaryEvents: []peer.PrimaryEvent{establish}, Bindings: []peer.Binding{binding}, Evidence: []peer.TransportEvidence{evidence}, Credentials: []persistence.PortableCredential{{CredentialID: "credential-1", PeerID: primary, Method: peer.CredentialPassphrase, CreatedAt: now}}, AuthorityDecisions: []peer.AuthorityDecision{decision, nonExpiring, oneTime}, ApprovalConsumptions: []peer.ApprovalConsumption{consumption}, AuthorityHighWater: now.Add(2 * time.Hour), Secrets: dollstate.Secrets{Items: []dollstate.SecretItem{{Key: "known-name", Value: "portable-value", Source: "doll"}}}, LegacyOwner: []dollstate.Provenance{{Kind: "legacy_owner", Source: "v1", Content: "Owner text"}}, LegacyAuth: dollstate.Auth{Token: "legacy-token"}}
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
	service, err := peer.NewService(store.(peer.Store), dollID, peer.WithClock(func() time.Time { return now.Add(3 * time.Hour) }))
	if err != nil {
		t.Fatal(err)
	}
	result, err := service.ReconcileCurrent(ctx, peer.AuthorityQuery{Action: nonExpiring.Action, RequireExplicitApproval: true})
	if err != nil || result.Effect != peer.EffectiveRequireApproval {
		t.Fatalf("quarantined allowance became effective after restart: %+v err=%v", result, err)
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

func TestPeerAuthorityV2QuarantineReexportsAndBlocksExactPendingProhibition(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 2, 3, 10, 0, 0, 0, time.UTC)
	dollID := "doll-m103-chain"
	primary := peer.ID("31111111-1111-4111-8111-111111111111")
	ordinary := peer.ID("32222222-2222-4222-8222-222222222222")
	action := peer.ActionScope{Capability: "core.communication", Operation: "send_text", Resource: string(ordinary)}
	evidence := peer.TransportEvidence{EvidenceID: peer.GatewayEvidenceID("gateway-a", "telegram", "42"), GatewayInstance: "gateway-a", Transport: "gateway", AccountNamespace: "telegram", AccountSubject: "42", Method: peer.EvidenceMethodGatewayAccount, AuthenticatedAt: now}
	binding := peer.Binding{SchemaVersion: 1, BindingID: "chain-binding", PeerID: primary, Claim: peer.Claim{Namespace: "telegram", Subject: "42", DisplayName: "Ada"}, Evidence: evidence, Verification: peer.Verification{Method: peer.VerificationMethodRecognition, Scope: []string{peer.ScopeConversation}, Assurance: peer.AssuranceAccount, VerifiedAt: now, Provenance: "source"}}
	establish := peer.PrimaryEvent{SchemaVersion: 1, EventID: "chain-primary", Type: peer.PrimaryEstablish, At: now, TieBreaker: "a", ActorKind: peer.ActorPeer, ActorPeerID: primary, PeerID: primary, Assurance: peer.AssuranceReverified, Provenance: "source"}
	prohibit := peer.AuthorityDecision{SchemaVersion: 1, DecisionID: "pending-prohibit", IssuerPeerID: primary, IssuerRoleAtIssue: peer.IssuerPrimaryPeer, Subject: peer.AuthoritySubject{DollID: dollID}, Action: action, Effect: peer.EffectProhibit, IssuedAt: now.Add(time.Minute), TieBreaker: "a", Provenance: "source", Assurance: peer.AssuranceReverified}
	allow := peer.AuthorityDecision{SchemaVersion: 1, DecisionID: "revoked-allow", IssuerPeerID: primary, IssuerRoleAtIssue: peer.IssuerPrimaryPeer, Subject: peer.AuthoritySubject{DollID: dollID}, Action: peer.ActionScope{Capability: "test.echo", Operation: "run"}, Effect: peer.EffectAllow, Use: peer.GrantReusable, IssuedAt: now, TieBreaker: "a", Provenance: "source", Assurance: peer.AssuranceReverified}
	revoke := peer.AuthorityDecision{SchemaVersion: 1, DecisionID: "revoke-allow", IssuerPeerID: primary, IssuerRoleAtIssue: peer.IssuerPrimaryPeer, Subject: allow.Subject, Action: allow.Action, Effect: peer.EffectRevoke, RevokesDecisionID: allow.DecisionID, IssuedAt: now.Add(time.Minute), TieBreaker: "b", Provenance: "source", Assurance: peer.AssuranceReverified}
	oneTime := peer.AuthorityDecision{SchemaVersion: 1, DecisionID: "chain-once", IssuerPeerID: primary, IssuerRoleAtIssue: peer.IssuerPrimaryPeer, Subject: allow.Subject, Action: peer.ActionScope{Capability: "test.once", Operation: "run"}, Effect: peer.EffectAllow, Use: peer.GrantOneTime, CorrelationID: "request", IssuedAt: now, TieBreaker: "c", Provenance: "source", Assurance: peer.AssuranceAccount}
	consumption := peer.ApprovalConsumption{SchemaVersion: 1, ConsumptionID: "chain-consumption", DecisionID: oneTime.DecisionID, CorrelationID: "request", AttemptID: "attempt", ConsumedAt: now.Add(time.Minute), Provenance: "source"}
	grant := peer.DelegationEvent{SchemaVersion: 1, EventID: "delegation-grant", Type: peer.DelegationGranted, DelegationID: "delegation", GrantorPeerID: primary, GranteePeerID: ordinary, Subject: allow.Subject, Action: allow.Action, At: now, TieBreaker: "a", VerifiedAt: now, Assurance: peer.AssuranceReverified, Provenance: "source"}
	delegationRevoke := peer.DelegationEvent{SchemaVersion: 1, EventID: "delegation-revoke", Type: peer.DelegationRevoked, DelegationID: grant.DelegationID, GrantorPeerID: primary, GranteePeerID: ordinary, Subject: allow.Subject, Action: allow.Action, At: now.Add(time.Minute), TieBreaker: "b", VerifiedAt: now.Add(time.Minute), Assurance: peer.AssuranceReverified, Provenance: "source"}
	state := persistence.PortablePeerAuthorityState{
		Identities: []peer.Identity{{SchemaVersion: 1, ID: primary, CreatedAt: now}, {SchemaVersion: 1, ID: ordinary, CreatedAt: now}}, PrimaryEvents: []peer.PrimaryEvent{establish},
		Relationships: []persistence.PortableRelationship{{Relationship: peer.Relationship{PeerID: primary, StateRevision: 1, RecognizedAt: now, Provenance: "source"}}},
		Bindings:      []peer.Binding{binding}, Evidence: []peer.TransportEvidence{evidence}, Credentials: []persistence.PortableCredential{{CredentialID: "chain-credential", PeerID: primary, Method: peer.CredentialTOTP, CreatedAt: now}},
		AuthorityDecisions: []peer.AuthorityDecision{allow, oneTime, prohibit, revoke}, DelegationEvents: []peer.DelegationEvent{grant, delegationRevoke}, ApprovalConsumptions: []peer.ApprovalConsumption{consumption}, AuthorityHighWater: now.Add(2 * time.Hour),
		LegacyOwner: []dollstate.Provenance{{Kind: "legacy_owner", Source: "v1", Content: "legacy"}}, LegacyAuth: dollstate.Auth{Token: "legacy"},
		AuthorityResolutions: []persistence.PortableAuthorityResolution{{RecordID: "historical-prohibit", Resolution: "dismiss", ResolvedBy: primary, ResolvedAt: now.Add(90 * time.Minute)}},
	}
	archiveA := encodePeerAuthorityArchive(t, dollID, snapshotStore{state})
	storeB, closeB := freshPeerAuthorityStore(t, dollID)
	defer closeB()
	if _, err := RestorePeerAuthorityV2(ctx, archiveA, storeB); err != nil {
		t.Fatal(err)
	}
	// B observes the same deterministic Gateway evidence identity through its
	// own trusted ingress. The fresh local observation must not overwrite or be
	// confused with A's quarantined evidence.
	observer, err := peer.NewService(storeB.(peer.Store), dollID, peer.WithClock(func() time.Time { return now.Add(30 * time.Minute) }))
	if err != nil {
		t.Fatal(err)
	}
	fresh, err := observer.ObserveGateway(ctx, "gateway-a", "telegram", "42", now.Add(30*time.Minute))
	if err != nil || fresh.EvidenceID != evidence.EvidenceID {
		t.Fatalf("fresh evidence=%+v err=%v", fresh, err)
	}
	if resolution, resolveErr := observer.ResolveEvidenceID(ctx, fresh.EvidenceID); resolveErr != nil || resolution.Status != peer.ResolutionUnknown {
		t.Fatalf("imported binding was trusted by fresh evidence: %+v err=%v", resolution, resolveErr)
	}

	service, err := peer.NewService(storeB.(peer.Store), dollID, peer.WithClock(func() time.Time { return now.Add(3 * time.Hour) }))
	if err != nil {
		t.Fatal(err)
	}
	result, err := service.ReconcileCurrent(ctx, peer.AuthorityQuery{Action: action})
	if err != nil || result.Effect != peer.EffectivePendingVerification || result.BasisDecisionID != prohibit.DecisionID {
		t.Fatalf("pending prohibition=%+v err=%v", result, err)
	}
	unrelated, err := service.ReconcileCurrent(ctx, peer.AuthorityQuery{Action: peer.ActionScope{Capability: "test.unrelated", Operation: "run"}})
	if err != nil || unrelated.Effect != peer.EffectiveAllow || !unrelated.DefaultAutonomy {
		t.Fatalf("unrelated=%+v err=%v", unrelated, err)
	}

	archiveB := encodePeerAuthorityArchive(t, dollID, storeB)
	storeC, closeC := freshPeerAuthorityStore(t, dollID)
	defer closeC()
	if _, err = RestorePeerAuthorityV2(ctx, archiveB, storeC); err != nil {
		t.Fatal(err)
	}
	exported, err := storeC.ExportPortablePeerAuthorityState(ctx, dollID)
	if err != nil {
		t.Fatal(err)
	}
	if len(exported.Bindings) != 0 || len(exported.Evidence) != 0 || len(exported.Credentials) != 0 || len(exported.AuthorityDecisions) != 0 || len(exported.DelegationEvents) != 0 || len(exported.ApprovalConsumptions) != 0 || len(exported.Quarantined) != 11 || len(exported.LegacyOwner) != 1 || exported.LegacyAuth.Token != "legacy" {
		t.Fatalf("A-B-C quarantine loss: %+v", exported)
	}
	resolutionRecord := quarantinedRecord(t, exported, "authority_resolution", "historical-prohibit@"+now.Add(90*time.Minute).UTC().Format(time.RFC3339Nano))
	if len(resolutionRecord.Versions) != 1 {
		t.Fatalf("resolution provenance versions=%d", len(resolutionRecord.Versions))
	}
	evidenceRecord := quarantinedRecord(t, exported, "evidence", evidence.EvidenceID)
	if len(evidenceRecord.Versions) != 2 {
		t.Fatalf("evidence provenance versions=%d", len(evidenceRecord.Versions))
	}
	var first, second peer.TransportEvidence
	if json.Unmarshal(evidenceRecord.Versions[0], &first) != nil || json.Unmarshal(evidenceRecord.Versions[1], &second) != nil {
		t.Fatal("decode evidence versions")
	}
	if first.AuthenticatedAt.Equal(second.AuthenticatedAt) || first.EvidenceID != second.EvidenceID {
		t.Fatalf("evidence provenance not preserved: %+v %+v", first, second)
	}
	if live, listErr := storeC.(interface {
		ListPeerEvidence(context.Context, string) ([]peer.TransportEvidence, error)
	}).ListPeerEvidence(ctx, dollID); listErr != nil || len(live) != 0 {
		t.Fatalf("C trusted migrated evidence: %+v err=%v", live, listErr)
	}
	service, _ = peer.NewService(storeC.(peer.Store), dollID, peer.WithClock(func() time.Time { return now.Add(3 * time.Hour) }))
	result, err = service.ReconcileCurrent(ctx, peer.AuthorityQuery{Action: action})
	if err != nil || result.Effect != peer.EffectivePendingVerification {
		t.Fatalf("restart pending=%+v err=%v", result, err)
	}
}

func quarantinedRecord(t *testing.T, state persistence.PortablePeerAuthorityState, kind, id string) persistence.PortableQuarantinedRecord {
	t.Helper()
	for _, record := range state.Quarantined {
		if record.Kind == kind && record.RecordID == id {
			return record
		}
	}
	t.Fatalf("missing quarantined record %s/%s", kind, id)
	return persistence.PortableQuarantinedRecord{}
}

func TestPeerAuthorityV2EmptyIncomingSecretsCannotEraseDestination(t *testing.T) {
	ctx := context.Background()
	dollID := "doll-secret-conflict"
	store, closeStore := freshPeerAuthorityStore(t, dollID)
	defer closeStore()
	state, err := store.LoadDoll(ctx, dollID)
	if err != nil {
		t.Fatal(err)
	}
	state.Secrets = dollstate.Secrets{Items: []dollstate.SecretItem{{Key: "existing", Value: "keep", Source: "doll"}}}
	if err = store.SaveDoll(ctx, state); err != nil {
		t.Fatal(err)
	}
	archive := encodePeerAuthorityArchive(t, dollID, snapshotStore{state: persistence.PortablePeerAuthorityState{Secrets: dollstate.Secrets{}}})
	if _, err = RestorePeerAuthorityV2(ctx, archive, store); !errors.Is(err, persistence.ErrRestoreConflict) {
		t.Fatalf("restore=%v", err)
	}
	after, _ := store.LoadDoll(ctx, dollID)
	if len(after.Secrets.Items) != 1 || after.Secrets.Items[0].Value != "keep" {
		t.Fatalf("destination secret changed: %+v", after.Secrets)
	}
}

func encodePeerAuthorityArchive(t *testing.T, dollID string, store PeerAuthorityStore) *Archive {
	t.Helper()
	var card bytes.Buffer
	if _, err := EncodePeerAuthorityV2(context.Background(), dollID, store, &card, DefaultImportBounds()); err != nil {
		t.Fatal(err)
	}
	archive, err := ReadArchiveBytes(card.Bytes(), DefaultImportBounds())
	if err != nil {
		t.Fatal(err)
	}
	return archive
}

func freshPeerAuthorityStore(t *testing.T, dollID string) (interface {
	persistence.Store
	PeerAuthorityStore
}, func()) {
	t.Helper()
	raw, err := persistence.NewStore(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	store := raw.(interface {
		persistence.Store
		PeerAuthorityStore
	})
	base := dollstate.NewDollState()
	base.Identity = dollstate.Identity{DollID: dollID, CanonicalName: "Restored"}
	if err = store.SaveDoll(context.Background(), &base); err != nil {
		raw.Close()
		t.Fatal(err)
	}
	return store, func() { _ = raw.Close() }
}
