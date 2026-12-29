package dollcard

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	peer "github.com/Neon-Dolls/neondoll/Core/Peer"
	persistence "github.com/Neon-Dolls/neondoll/Core/Persistence"
)

var peerAuthoritySections = []SectionKind{SectionPeers, SectionAuthority, SectionSecrets, SectionLegacyOwner, SectionLegacyAuth}

type PeerAuthorityStore interface {
	ExportPortablePeerAuthorityState(context.Context, string) (persistence.PortablePeerAuthorityState, error)
	ImportPortablePeerAuthorityState(context.Context, string, string, persistence.PortablePeerAuthorityState, []byte) error
}

type PeerAuthorityMigrationReport struct {
	Compatibility            ImportCompatibilityReport `json:"compatibility"`
	RequiresVerification     []string                  `json:"requires_verification,omitempty"`
	RequiresDestinationSetup []string                  `json:"requires_destination_setup,omitempty"`
	AlreadyImported          bool                      `json:"already_imported,omitempty"`
}

// EncodePeerAuthorityV2 writes the explicit M10.3 slice. Bindings, transport
// evidence, authority provenance and credential metadata are intentionally
// retained even though a destination must not trust them merely because they
// were serialized by another installation.
func EncodePeerAuthorityV2(ctx context.Context, dollID string, store PeerAuthorityStore, dst io.Writer, bounds ImportBounds) (PeerAuthorityMigrationReport, error) {
	var report PeerAuthorityMigrationReport
	if store == nil || dst == nil || strings.TrimSpace(dollID) == "" {
		return report, ErrInvalidArchive
	}
	state, err := store.ExportPortablePeerAuthorityState(ctx, dollID)
	if err != nil {
		return report, err
	}
	if err = validatePeerAuthorityState(dollID, state); err != nil {
		return report, err
	}
	sections := requiredEmptySections()
	payloads := map[string][]byte{}
	peers := struct {
		Identities    []peer.Identity                    `json:"identities"`
		Relationships []persistence.PortableRelationship `json:"relationships"`
		Bindings      []peer.Binding                     `json:"bindings"`
		Evidence      []peer.TransportEvidence           `json:"evidence"`
		Credentials   []persistence.PortableCredential   `json:"credentials"`
		PrimaryEvents []peer.PrimaryEvent                `json:"primary_events"`
	}{state.Identities, state.Relationships, state.Bindings, state.Evidence, state.Credentials, state.PrimaryEvents}
	authority := struct {
		Decisions    []peer.AuthorityDecision                  `json:"decisions"`
		Delegations  []peer.DelegationEvent                    `json:"delegations"`
		Consumptions []peer.ApprovalConsumption                `json:"consumptions"`
		HighWater    any                                       `json:"high_water"`
		Quarantined  []persistence.PortableQuarantinedRecord   `json:"quarantined,omitempty"`
		Resolutions  []persistence.PortableAuthorityResolution `json:"resolutions,omitempty"`
	}{state.AuthorityDecisions, state.DelegationEvents, state.ApprovalConsumptions, state.AuthorityHighWater, state.Quarantined, state.AuthorityResolutions}
	setSectionPayload(sections, SectionPeers, map[string][]byte{"peers/peers.json": mustJSON(peers)}, payloads)
	setSectionPayload(sections, SectionAuthority, map[string][]byte{"authority/authority.json": mustJSON(authority)}, payloads)
	setSectionPayload(sections, SectionSecrets, map[string][]byte{"secrets/secrets.json": mustJSON(state.Secrets)}, payloads)
	setSectionPayload(sections, SectionLegacyOwner, map[string][]byte{"legacy/owner.json": mustJSON(state.LegacyOwner)}, payloads)
	setSectionPayload(sections, SectionLegacyAuth, map[string][]byte{"legacy/auth.json": mustJSON(state.LegacyAuth)}, payloads)
	index := IndexV2{Version: ContractVersion2, DollID: dollID, Coverage: &ArchiveCoverage{Mode: CoveragePartial, RepresentedSections: sectionNames(peerAuthoritySections)}, Sections: sections}
	report.RequiresVerification = unverifiedItems(state)
	report.RequiresDestinationSetup = credentialItems(state)
	return report, WriteArchiveV2(dst, index, payloads, bounds)
}

func sectionNames(values []SectionKind) []string {
	out := make([]string, len(values))
	for i, v := range values {
		out[i] = string(v)
	}
	sort.Strings(out)
	return out
}

// RestorePeerAuthorityV2 validates every represented M10.3 section before the
// persistence transaction publishes any state.
func RestorePeerAuthorityV2(ctx context.Context, archive *Archive, store PeerAuthorityStore) (PeerAuthorityMigrationReport, error) {
	var report PeerAuthorityMigrationReport
	var err error
	if archive == nil || archive.Index == nil || store == nil {
		return report, ErrInvalidArchive
	}
	report.Compatibility = ImportCompatibilityReport{Index: archive.Parsed.Report}
	for _, issue := range archive.Parsed.Report.Issues {
		if issue.Code == "unknown_required_section" || issue.Code == "unsupported_section_version" || issue.Code == "missing_section" {
			return report, fmt.Errorf("%w: %s", ErrUnsupportedRequired, issue.SectionID)
		}
	}
	for _, kind := range peerAuthoritySections {
		if !archive.Index.SectionRepresented(string(kind)) {
			return report, fmt.Errorf("%w: %s", ErrUnsupportedRequired, kind)
		}
	}
	state, err := decodePeerAuthorityState(archive)
	if err != nil {
		return report, err
	}
	report.RequiresVerification = unverifiedItems(state)
	report.RequiresDestinationSetup = credentialItems(state)
	reportBytes, _ := json.Marshal(report)
	snapshot, _ := json.Marshal(state)
	sum := sha256.Sum256(snapshot)
	importID := hex.EncodeToString(sum[:])
	if err = store.ImportPortablePeerAuthorityState(ctx, archive.Index.DollID, importID, state, reportBytes); err != nil {
		return report, err
	}
	return report, nil
}

func decodePeerAuthorityState(archive *Archive) (persistence.PortablePeerAuthorityState, error) {
	if archive == nil || archive.Index == nil {
		return persistence.PortablePeerAuthorityState{}, ErrInvalidArchive
	}
	var state persistence.PortablePeerAuthorityState
	var err error
	var peers struct {
		Identities    []peer.Identity                    `json:"identities"`
		Relationships []persistence.PortableRelationship `json:"relationships"`
		Bindings      []peer.Binding                     `json:"bindings"`
		Evidence      []peer.TransportEvidence           `json:"evidence"`
		Credentials   []persistence.PortableCredential   `json:"credentials"`
		PrimaryEvents []peer.PrimaryEvent                `json:"primary_events"`
	}
	var authority struct {
		Decisions    []peer.AuthorityDecision                  `json:"decisions"`
		Delegations  []peer.DelegationEvent                    `json:"delegations"`
		Consumptions []peer.ApprovalConsumption                `json:"consumptions"`
		HighWater    json.RawMessage                           `json:"high_water"`
		Quarantined  []persistence.PortableQuarantinedRecord   `json:"quarantined,omitempty"`
		Resolutions  []persistence.PortableAuthorityResolution `json:"resolutions,omitempty"`
	}
	if err = decodeOwned(archive, SectionPeers, "peers/peers.json", &peers); err != nil {
		return state, err
	}
	if err = decodeOwned(archive, SectionAuthority, "authority/authority.json", &authority); err != nil {
		return state, err
	}
	if err = decodeOwned(archive, SectionSecrets, "secrets/secrets.json", &state.Secrets); err != nil {
		return state, err
	}
	if err = decodeOwned(archive, SectionLegacyOwner, "legacy/owner.json", &state.LegacyOwner); err != nil {
		return state, err
	}
	if err = decodeOwned(archive, SectionLegacyAuth, "legacy/auth.json", &state.LegacyAuth); err != nil {
		return state, err
	}
	state.Identities, state.Relationships, state.Bindings, state.Evidence, state.Credentials, state.PrimaryEvents = peers.Identities, peers.Relationships, peers.Bindings, peers.Evidence, peers.Credentials, peers.PrimaryEvents
	state.AuthorityDecisions, state.DelegationEvents, state.ApprovalConsumptions = authority.Decisions, authority.Delegations, authority.Consumptions
	state.Quarantined = authority.Quarantined
	state.AuthorityResolutions = authority.Resolutions
	if len(authority.HighWater) > 0 && string(authority.HighWater) != "null" {
		if err = json.Unmarshal(authority.HighWater, &state.AuthorityHighWater); err != nil {
			return state, ErrInvalidArchive
		}
	}
	for _, v := range state.AuthorityDecisions {
		if v.IssuedAt.After(state.AuthorityHighWater) {
			state.AuthorityHighWater = v.IssuedAt
		}
	}
	for _, v := range state.DelegationEvents {
		if v.At.After(state.AuthorityHighWater) {
			state.AuthorityHighWater = v.At
		}
	}
	for _, v := range state.ApprovalConsumptions {
		if v.ConsumedAt.After(state.AuthorityHighWater) {
			state.AuthorityHighWater = v.ConsumedAt
		}
	}
	if err = validatePeerAuthorityState(archive.Index.DollID, state); err != nil {
		return state, err
	}
	return state, nil
}

func decodeOwned(archive *Archive, kind SectionKind, path string, dst any) error {
	var section *SectionIndex
	for i := range archive.Index.Sections {
		if archive.Index.Sections[i].Kind == kind {
			section = &archive.Index.Sections[i]
			break
		}
	}
	if section == nil {
		return ErrInvalidArchive
	}
	if section.Empty {
		return nil
	}
	if len(section.Entries) != 1 || section.Entries[0].Path != path {
		return fmt.Errorf("%w: invalid %s section ownership", ErrInvalidArchive, kind)
	}
	data, ok := archive.Payloads[path]
	if !ok || json.Unmarshal(data, dst) != nil {
		return ErrInvalidArchive
	}
	return nil
}

func validatePeerAuthorityState(dollID string, s persistence.PortablePeerAuthorityState) error {
	ids := map[peer.ID]bool{}
	for _, v := range s.Identities {
		if v.Validate() != nil || ids[v.ID] {
			return ErrInvalidArchive
		}
		ids[v.ID] = true
	}
	for _, v := range s.Relationships {
		if !ids[v.Relationship.PeerID] || v.Relationship.StateRevision == 0 {
			return ErrInvalidArchive
		}
		if v.Description != nil && (v.Description.Validate() != nil || v.Description.PeerID != v.Relationship.PeerID) {
			return ErrInvalidArchive
		}
	}
	primaryState, err := peer.ReplayPrimary(s.PrimaryEvents)
	if err != nil {
		return ErrInvalidArchive
	}
	for _, v := range s.PrimaryEvents {
		if !ids[v.PeerID] || v.TargetPeerID != "" && !ids[v.TargetPeerID] {
			return ErrInvalidArchive
		}
	}
	if primaryState.PeerID != "" {
		found := false
		for _, v := range s.Relationships {
			if v.Relationship.PeerID == primaryState.PeerID && v.Relationship.Active() {
				found = true
				break
			}
		}
		if !found {
			return ErrInvalidArchive
		}
	}
	for _, v := range s.Bindings {
		if v.Validate() != nil || !ids[v.PeerID] {
			return ErrInvalidArchive
		}
	}
	validationAt := s.AuthorityHighWater
	for _, v := range s.AuthorityDecisions {
		if v.Validate() != nil || v.Subject.DollID != dollID {
			return ErrInvalidArchive
		}
		if v.IssuedAt.After(validationAt) {
			validationAt = v.IssuedAt
		}
	}
	delegations, err := peer.ReplayDelegations(s.DelegationEvents)
	if err != nil {
		return ErrInvalidArchive
	}
	for _, v := range s.ApprovalConsumptions {
		if v.Validate() != nil {
			return ErrInvalidArchive
		}
		if v.ConsumedAt.After(validationAt) {
			validationAt = v.ConsumedAt
		}
	}
	if err = validateQuarantinedRecords(s.Quarantined); err != nil {
		return ErrInvalidArchive
	}
	for _, value := range s.AuthorityResolutions {
		if strings.TrimSpace(value.RecordID) == "" || (value.Resolution != "dismiss" && value.Resolution != "supersede") || value.ResolvedBy == "" || value.ResolvedAt.IsZero() || (value.Resolution == "supersede") != (value.ResolutionDecisionID != "") {
			return ErrInvalidArchive
		}
	}
	quarantined := make(map[string]bool, len(s.Quarantined))
	for _, value := range s.Quarantined {
		quarantined[value.Kind+"\x00"+value.RecordID] = true
	}
	for _, value := range s.Bindings {
		if quarantined["binding\x00"+value.BindingID] {
			return ErrInvalidArchive
		}
	}
	for _, value := range s.Evidence {
		if quarantined["evidence\x00"+value.EvidenceID] {
			return ErrInvalidArchive
		}
	}
	for _, value := range s.Credentials {
		if quarantined["credential\x00"+value.CredentialID] {
			return ErrInvalidArchive
		}
	}
	for _, value := range s.AuthorityDecisions {
		if quarantined["authority\x00"+value.DecisionID] {
			return ErrInvalidArchive
		}
	}
	for _, value := range s.DelegationEvents {
		if quarantined["delegation\x00"+value.EventID] {
			return ErrInvalidArchive
		}
	}
	for _, value := range s.ApprovalConsumptions {
		if quarantined["consumption\x00"+value.ConsumptionID] {
			return ErrInvalidArchive
		}
	}
	if validationAt.IsZero() {
		validationAt = time.Unix(1, 0).UTC()
	}
	validationAt = validationAt.Add(time.Nanosecond)
	if _, err = peer.ReconcileAuthority(s.AuthorityDecisions, delegations, s.ApprovalConsumptions, peer.AuthorityQuery{Subject: peer.AuthoritySubject{DollID: dollID}, Action: peer.ActionScope{Capability: "dollcard.validation", Operation: "validate"}, At: validationAt, AttemptID: "dollcard-validation"}); err != nil {
		return ErrInvalidArchive
	}
	seen := map[string]bool{}
	for _, v := range s.Secrets.Items {
		if strings.TrimSpace(v.Key) == "" || seen[v.Key] {
			return ErrInvalidArchive
		}
		seen[v.Key] = true
	}
	return nil
}

func validateQuarantinedRecords(records []persistence.PortableQuarantinedRecord) error {
	seen := make(map[string]bool, len(records))
	for _, record := range records {
		key := record.Kind + "\x00" + record.RecordID
		if strings.TrimSpace(record.RecordID) == "" || seen[key] || len(record.Versions) == 0 {
			return ErrInvalidArchive
		}
		seen[key] = true
		versions := map[string]bool{}
		for _, data := range record.Versions {
			if !json.Valid(data) || versions[string(data)] {
				return ErrInvalidArchive
			}
			versions[string(data)] = true
			switch record.Kind {
			case "binding":
				var value peer.Binding
				if json.Unmarshal(data, &value) != nil || value.Validate() != nil || value.BindingID != record.RecordID {
					return ErrInvalidArchive
				}
			case "evidence":
				var value peer.TransportEvidence
				if json.Unmarshal(data, &value) != nil || value.EvidenceID != record.RecordID || strings.TrimSpace(value.Transport) == "" || strings.TrimSpace(value.Method) == "" || value.AuthenticatedAt.IsZero() {
					return ErrInvalidArchive
				}
			case "credential":
				var value persistence.PortableCredential
				if json.Unmarshal(data, &value) != nil || value.CredentialID != record.RecordID || value.PeerID == "" || value.CreatedAt.IsZero() || value.Method == "" {
					return ErrInvalidArchive
				}
			case "authority":
				var value peer.AuthorityDecision
				if json.Unmarshal(data, &value) != nil || value.Validate() != nil || value.DecisionID != record.RecordID {
					return ErrInvalidArchive
				}
			case "delegation":
				var value peer.DelegationEvent
				if json.Unmarshal(data, &value) != nil || value.Validate() != nil || value.EventID != record.RecordID {
					return ErrInvalidArchive
				}
			case "consumption":
				var value peer.ApprovalConsumption
				if json.Unmarshal(data, &value) != nil || value.Validate() != nil || value.ConsumptionID != record.RecordID {
					return ErrInvalidArchive
				}
			case "authority_resolution":
				var value persistence.PortableAuthorityResolution
				if json.Unmarshal(data, &value) != nil || value.RecordID == "" || (value.Resolution != "dismiss" && value.Resolution != "supersede") || value.ResolvedBy == "" || value.ResolvedAt.IsZero() {
					return ErrInvalidArchive
				}
			default:
				return ErrInvalidArchive
			}
		}
	}
	return nil
}

func unverifiedItems(s persistence.PortablePeerAuthorityState) []string {
	var out []string
	for _, v := range s.Evidence {
		out = append(out, "evidence:"+v.EvidenceID)
	}
	for _, v := range s.Bindings {
		out = append(out, "binding:"+v.BindingID)
	}
	for _, v := range s.AuthorityDecisions {
		out = append(out, "authority:"+v.DecisionID)
	}
	for _, v := range s.DelegationEvents {
		out = append(out, "delegation:"+v.EventID)
	}
	for _, v := range s.PrimaryEvents {
		out = append(out, "primary_event:"+v.EventID)
	}
	for _, v := range s.Quarantined {
		out = append(out, "quarantine:"+v.Kind+":"+v.RecordID)
	}
	sort.Strings(out)
	return out
}
func credentialItems(s persistence.PortablePeerAuthorityState) []string {
	out := make([]string, 0, len(s.Credentials))
	for _, v := range s.Credentials {
		out = append(out, "credential:"+v.CredentialID)
	}
	for _, record := range s.Quarantined {
		if record.Kind == "credential" {
			out = append(out, "credential:"+record.RecordID)
		}
	}
	sort.Strings(out)
	return out
}
