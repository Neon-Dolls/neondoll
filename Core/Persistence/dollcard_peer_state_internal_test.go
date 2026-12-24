package persistence

import (
	"encoding/json"
	"testing"
	"time"

	peer "github.com/Neon-Dolls/neondoll/Core/Peer"
)

func TestCoalesceLiveQuarantineCoversEveryStableRecordIdentity(t *testing.T) {
	now := time.Date(2026, 2, 4, 10, 0, 0, 0, time.UTC)
	primary := peer.ID("41111111-1111-4111-8111-111111111111")
	binding := peer.Binding{BindingID: "binding"}
	evidence := peer.TransportEvidence{EvidenceID: "evidence", AuthenticatedAt: now}
	credential := PortableCredential{CredentialID: "credential", PeerID: primary, Method: peer.CredentialPassphrase, CreatedAt: now}
	decision := peer.AuthorityDecision{DecisionID: "decision"}
	delegation := peer.DelegationEvent{EventID: "delegation"}
	consumption := peer.ApprovalConsumption{ConsumptionID: "consumption"}
	state := PortablePeerAuthorityState{
		Bindings: []peer.Binding{binding}, Evidence: []peer.TransportEvidence{evidence}, Credentials: []PortableCredential{credential},
		AuthorityDecisions: []peer.AuthorityDecision{decision}, DelegationEvents: []peer.DelegationEvent{delegation}, ApprovalConsumptions: []peer.ApprovalConsumption{consumption},
		Quarantined: []PortableQuarantinedRecord{
			quarantineVersion("binding", binding.BindingID, peer.Binding{BindingID: binding.BindingID, SchemaVersion: 1}),
			quarantineVersion("evidence", evidence.EvidenceID, peer.TransportEvidence{EvidenceID: evidence.EvidenceID, AuthenticatedAt: now.Add(-time.Hour)}),
			quarantineVersion("credential", credential.CredentialID, PortableCredential{CredentialID: credential.CredentialID, PeerID: primary, Method: peer.CredentialTOTP, CreatedAt: now.Add(-time.Hour)}),
			quarantineVersion("authority", decision.DecisionID, peer.AuthorityDecision{DecisionID: decision.DecisionID, TieBreaker: "source"}),
			quarantineVersion("delegation", delegation.EventID, peer.DelegationEvent{EventID: delegation.EventID, TieBreaker: "source"}),
			quarantineVersion("consumption", consumption.ConsumptionID, peer.ApprovalConsumption{ConsumptionID: consumption.ConsumptionID, AttemptID: "source"}),
		},
	}
	if err := coalesceLiveQuarantine(&state); err != nil {
		t.Fatal(err)
	}
	if len(state.Bindings)+len(state.Evidence)+len(state.Credentials)+len(state.AuthorityDecisions)+len(state.DelegationEvents)+len(state.ApprovalConsumptions) != 0 {
		t.Fatalf("colliding live records remained canonical: %+v", state)
	}
	if len(state.Quarantined) != 6 {
		t.Fatalf("quarantine identities=%d", len(state.Quarantined))
	}
	for _, record := range state.Quarantined {
		if len(record.Versions) != 2 {
			t.Fatalf("%s/%s versions=%d", record.Kind, record.RecordID, len(record.Versions))
		}
	}
}

func quarantineVersion(kind, id string, value any) PortableQuarantinedRecord {
	data, _ := json.Marshal(value)
	return PortableQuarantinedRecord{Kind: kind, RecordID: id, Versions: []json.RawMessage{data}}
}
