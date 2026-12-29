package persistence

import (
	"encoding/json"
	"testing"
	"time"

	peer "github.com/Neon-Dolls/neondoll/Core/Peer"
)

func TestDecodeQuarantinedAuthorityPreservesVersionedSupersessionScopes(t *testing.T) {
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	base := peer.AuthorityDecision{SchemaVersion: 1, DecisionID: "collision", IssuerPeerID: "11111111-1111-4111-8111-111111111111", IssuerRoleAtIssue: peer.IssuerPrimaryPeer, Subject: peer.AuthoritySubject{DollID: "doll"}, Action: peer.ActionScope{Capability: "test", Operation: "run", Resource: "one"}, Effect: peer.EffectProhibit, IssuedAt: now, TieBreaker: "a", Provenance: "source", Assurance: peer.AssuranceReverified}
	other := base
	other.Action.Resource = "two"
	first, _ := json.Marshal(base)
	second, _ := json.Marshal(other)
	data, _ := json.Marshal(PortableQuarantinedRecord{Kind: "authority", RecordID: base.DecisionID, Versions: []json.RawMessage{first, second}})
	values, err := decodeQuarantinedAuthority(data, base.DecisionID)
	if err != nil || len(values) != 2 || values[0].Action.Resource != "one" || values[1].Action.Resource != "two" {
		t.Fatalf("decoded=%+v err=%v", values, err)
	}
}
