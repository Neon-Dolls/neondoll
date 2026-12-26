package persistence

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	peer "github.com/Neon-Dolls/neondoll/Core/Peer"
	"github.com/Neon-Dolls/neondoll/DollState"
)

// PortableRelationship is the current, bounded relationship state. Historical
// prose revisions are deliberately outside the DollCard contract.
type PortableRelationship struct {
	Relationship peer.Relationship             `json:"relationship"`
	Description  *peer.RelationshipDescription `json:"description,omitempty"`
}

// PortableCredential records ownership and method, never an installation
// encrypted verifier or TOTP seed. It therefore always requires setup after
// migration.
type PortableCredential struct {
	CredentialID string                `json:"credential_id"`
	PeerID       peer.ID               `json:"peer_id"`
	Method       peer.CredentialMethod `json:"method"`
	CreatedAt    time.Time             `json:"created_at"`
	RevokedAt    *time.Time            `json:"revoked_at,omitempty"`
}

// PortableQuarantinedRecord preserves one unresolved portable identity and
// every distinct representation observed across migrations. Versions remain
// opaque to live identity and authority tables until destination verification.
type PortableQuarantinedRecord struct {
	Kind     string            `json:"kind"`
	RecordID string            `json:"record_id"`
	Versions []json.RawMessage `json:"versions"`
}

// PortableAuthorityResolution preserves a destination-authenticated decision
// about imported authority as migration provenance. A later destination must
// verify the imported authority again; importing this history never activates
// a grant or clears a pending prohibition by itself.
type PortableAuthorityResolution struct {
	RecordID             string    `json:"record_id"`
	Resolution           string    `json:"resolution"`
	ResolutionDecisionID string    `json:"resolution_decision_id,omitempty"`
	ResolvedBy           peer.ID   `json:"resolved_by"`
	ResolvedAt           time.Time `json:"resolved_at"`
}

type PortablePeerAuthorityState struct {
	Identities           []peer.Identity               `json:"identities"`
	Relationships        []PortableRelationship        `json:"relationships"`
	PrimaryEvents        []peer.PrimaryEvent           `json:"primary_events"`
	Bindings             []peer.Binding                `json:"bindings"`
	Evidence             []peer.TransportEvidence      `json:"evidence"`
	Credentials          []PortableCredential          `json:"credentials"`
	AuthorityDecisions   []peer.AuthorityDecision      `json:"authority_decisions"`
	DelegationEvents     []peer.DelegationEvent        `json:"delegation_events"`
	ApprovalConsumptions []peer.ApprovalConsumption    `json:"approval_consumptions"`
	AuthorityHighWater   time.Time                     `json:"authority_high_water,omitempty"`
	Secrets              dollstate.Secrets             `json:"secrets"`
	LegacyOwner          []dollstate.Provenance        `json:"legacy_owner,omitempty"`
	LegacyAuth           dollstate.Auth                `json:"legacy_auth,omitempty"`
	Quarantined          []PortableQuarantinedRecord   `json:"quarantined,omitempty"`
	AuthorityResolutions []PortableAuthorityResolution `json:"authority_resolutions,omitempty"`
}

func (s *store) ExportPortablePeerAuthorityState(ctx context.Context, dollID string) (PortablePeerAuthorityState, error) {
	var out PortablePeerAuthorityState
	state, err := s.LoadDoll(ctx, dollID)
	if err != nil {
		return out, err
	}
	out.Secrets, out.LegacyAuth = state.Secrets, state.Auth
	for _, p := range state.Provenance {
		if p.Kind == "legacy_owner" || p.Kind == "legacy_auth" {
			out.LegacyOwner = append(out.LegacyOwner, p)
		}
	}
	if out.Identities, err = s.ListPeerIdentities(ctx, dollID); err != nil {
		return out, err
	}
	for _, id := range out.Identities {
		bindings, e := s.ListPeerBindings(ctx, dollID, id.ID)
		if e != nil {
			return out, e
		}
		out.Bindings = append(out.Bindings, bindings...)
		credentials, e := s.ListPeerCredentials(ctx, dollID, id.ID)
		if e != nil {
			return out, e
		}
		for _, c := range credentials {
			out.Credentials = append(out.Credentials, PortableCredential{c.CredentialID, c.PeerID, c.Method, c.CreatedAt, c.RevokedAt})
		}
	}
	if out.Evidence, err = s.ListPeerEvidence(ctx, dollID); err != nil {
		return out, err
	}
	summaries, err := s.ListPeerRelationships(ctx, dollID, peer.RelationshipQuery{Limit: 1000000, IncludeEnded: true})
	if err != nil {
		return out, err
	}
	for _, summary := range summaries {
		r, d, e := s.LoadPeerRelationship(ctx, dollID, summary.Relationship.PeerID)
		if e != nil {
			return out, e
		}
		out.Relationships = append(out.Relationships, PortableRelationship{r, d})
	}
	if out.PrimaryEvents, err = s.ListPrimaryEvents(ctx, dollID); err != nil {
		return out, err
	}
	if out.AuthorityDecisions, err = s.ListAuthorityDecisions(ctx, dollID); err != nil {
		return out, err
	}
	if out.DelegationEvents, err = s.ListAuthorityDelegationEvents(ctx, dollID); err != nil {
		return out, err
	}
	if out.ApprovalConsumptions, err = s.ListApprovalConsumptions(ctx, dollID); err != nil {
		return out, err
	}
	var raw string
	if e := s.db.QueryRowContext(ctx, `SELECT high_water_at FROM peer_authority_clock WHERE doll_id=?`, dollID).Scan(&raw); e == nil {
		out.AuthorityHighWater, err = time.Parse(time.RFC3339Nano, raw)
	} else if !errors.Is(e, sql.ErrNoRows) {
		err = e
	}
	if err == nil {
		rows, e := s.db.QueryContext(ctx, `SELECT record_id,resolution,COALESCE(resolution_decision_id,''),resolved_by,resolved_at FROM dollcard_authority_resolutions WHERE doll_id=? ORDER BY record_id`, dollID)
		if e != nil {
			return out, e
		}
		for rows.Next() {
			var v PortableAuthorityResolution
			var at string
			if e = rows.Scan(&v.RecordID, &v.Resolution, &v.ResolutionDecisionID, &v.ResolvedBy, &at); e != nil {
				_ = rows.Close()
				return out, e
			}
			if v.ResolvedAt, e = time.Parse(time.RFC3339Nano, at); e != nil {
				_ = rows.Close()
				return out, e
			}
			out.AuthorityResolutions = append(out.AuthorityResolutions, v)
		}
		if e = rows.Close(); e != nil {
			return out, e
		}
		err = s.mergeQuarantinedPortableState(ctx, dollID, &out)
	}
	return out, err
}

// PendingAuthorityVerification reports only unresolved, exact-scope imported
// prohibitions. Imported allowances never become authority, and imported
// revocations cannot lift a prohibition until destination verification has
// established the provenance of both records.
func (s *store) PendingAuthorityVerification(ctx context.Context, dollID string, subject peer.AuthoritySubject, action peer.ActionScope, at time.Time) ([]string, error) {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	return pendingAuthorityVerificationConn(ctx, conn, dollID, subject, action, at)
}

type authorityVerificationQuerier interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func pendingAuthorityVerificationConn(ctx context.Context, q authorityVerificationQuerier, dollID string, subject peer.AuthoritySubject, action peer.ActionScope, at time.Time) ([]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT u.record_json FROM dollcard_unverified_records u
		WHERE u.doll_id=? AND u.kind='authority' AND NOT EXISTS (
			SELECT 1 FROM dollcard_authority_resolutions r WHERE r.doll_id=u.doll_id AND r.record_id=u.record_id)
		ORDER BY u.record_id`, dollID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var data []byte
		if err = rows.Scan(&data); err != nil {
			return nil, peer.ErrInvalidDecision
		}
		versions := []json.RawMessage{data}
		var record PortableQuarantinedRecord
		if json.Unmarshal(data, &record) == nil && record.Kind == "authority" && len(record.Versions) > 0 {
			versions = record.Versions
		}
		for _, version := range versions {
			var decision peer.AuthorityDecision
			if json.Unmarshal(version, &decision) != nil {
				return nil, peer.ErrInvalidDecision
			}
			if decision.Effect != peer.EffectProhibit || decision.Subject != subject || decision.Action != action || decision.IssuedAt.After(at) || (decision.ExpiresAt != nil && !decision.ExpiresAt.After(at)) {
				continue
			}
			ids = append(ids, decision.DecisionID)
			break
		}
	}
	return ids, rows.Err()
}

func (s *store) mergeQuarantinedPortableState(ctx context.Context, dollID string, out *PortablePeerAuthorityState) error {
	rows, err := s.db.QueryContext(ctx, `SELECT kind,record_id,record_json FROM dollcard_unverified_records WHERE doll_id=? ORDER BY kind,record_id`, dollID)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var kind, recordID string
		var data []byte
		if err = rows.Scan(&kind, &recordID, &data); err != nil {
			return err
		}
		var record PortableQuarantinedRecord
		if json.Unmarshal(data, &record) != nil || record.Kind == "" || record.RecordID == "" || len(record.Versions) == 0 {
			record = PortableQuarantinedRecord{Kind: kind, RecordID: recordID, Versions: []json.RawMessage{append([]byte(nil), data...)}}
		}
		if record.Kind != kind || record.RecordID != recordID {
			return fmt.Errorf("decode quarantined %s: identity mismatch", kind)
		}
		switch kind {
		case "legacy_owner":
			var v dollstate.Provenance
			if err = json.Unmarshal(record.Versions[len(record.Versions)-1], &v); err == nil {
				out.LegacyOwner = append(out.LegacyOwner, v)
			}
		case "legacy_auth":
			err = json.Unmarshal(record.Versions[len(record.Versions)-1], &out.LegacyAuth)
		default:
			out.Quarantined = append(out.Quarantined, record)
		}
		if err != nil {
			return fmt.Errorf("decode quarantined %s: %w", kind, err)
		}
	}
	if err = rows.Err(); err != nil {
		return err
	}
	return coalesceLiveQuarantine(out)
}

func coalesceLiveQuarantine(out *PortablePeerAuthorityState) error {
	byKey := make(map[string]int, len(out.Quarantined))
	for i := range out.Quarantined {
		key := out.Quarantined[i].Kind + "\x00" + out.Quarantined[i].RecordID
		if _, exists := byKey[key]; exists {
			return fmt.Errorf("duplicate quarantined identity %s/%s", out.Quarantined[i].Kind, out.Quarantined[i].RecordID)
		}
		byKey[key] = i
		out.Quarantined[i].Versions = uniqueJSONVersions(out.Quarantined[i].Versions)
	}
	coalesce := func(kind, id string, value any) (bool, error) {
		index, exists := byKey[kind+"\x00"+id]
		if !exists {
			return false, nil
		}
		data, err := json.Marshal(value)
		if err != nil {
			return false, err
		}
		out.Quarantined[index].Versions = uniqueJSONVersions(append(out.Quarantined[index].Versions, data))
		return true, nil
	}
	var bindings []peer.Binding
	for _, value := range out.Bindings {
		merged, err := coalesce("binding", value.BindingID, value)
		if err != nil {
			return err
		}
		if !merged {
			bindings = append(bindings, value)
		}
	}
	out.Bindings = bindings
	var evidence []peer.TransportEvidence
	for _, value := range out.Evidence {
		merged, err := coalesce("evidence", value.EvidenceID, value)
		if err != nil {
			return err
		}
		if !merged {
			evidence = append(evidence, value)
		}
	}
	out.Evidence = evidence
	var credentials []PortableCredential
	for _, value := range out.Credentials {
		merged, err := coalesce("credential", value.CredentialID, value)
		if err != nil {
			return err
		}
		if !merged {
			credentials = append(credentials, value)
		}
	}
	out.Credentials = credentials
	var decisions []peer.AuthorityDecision
	for _, value := range out.AuthorityDecisions {
		merged, err := coalesce("authority", value.DecisionID, value)
		if err != nil {
			return err
		}
		if !merged {
			decisions = append(decisions, value)
		}
	}
	out.AuthorityDecisions = decisions
	var delegations []peer.DelegationEvent
	for _, value := range out.DelegationEvents {
		merged, err := coalesce("delegation", value.EventID, value)
		if err != nil {
			return err
		}
		if !merged {
			delegations = append(delegations, value)
		}
	}
	out.DelegationEvents = delegations
	var consumptions []peer.ApprovalConsumption
	for _, value := range out.ApprovalConsumptions {
		merged, err := coalesce("consumption", value.ConsumptionID, value)
		if err != nil {
			return err
		}
		if !merged {
			consumptions = append(consumptions, value)
		}
	}
	out.ApprovalConsumptions = consumptions
	return nil
}

func uniqueJSONVersions(values []json.RawMessage) []json.RawMessage {
	unique := make([]json.RawMessage, 0, len(values))
	for _, value := range values {
		var compact bytes.Buffer
		if json.Compact(&compact, value) != nil {
			continue
		}
		data := append([]byte(nil), compact.Bytes()...)
		duplicate := false
		for _, prior := range unique {
			if bytes.Equal(prior, data) {
				duplicate = true
				break
			}
		}
		if !duplicate {
			unique = append(unique, data)
		}
	}
	return unique
}

func (s *store) ListApprovalConsumptions(ctx context.Context, dollID string) ([]peer.ApprovalConsumption, error) {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	return listApprovalConsumptionsConn(ctx, conn, dollID)
}

// ImportPortablePeerAuthorityState atomically publishes portable identity,
// relationship and allegiance state. Deployment-authentication evidence and
// authority assertions are retained verbatim in quarantine, never activated.
func (s *store) ImportPortablePeerAuthorityState(ctx context.Context, dollID, importID string, in PortablePeerAuthorityState, report []byte) error {
	if strings.TrimSpace(dollID) == "" || strings.TrimSpace(importID) == "" || !json.Valid(report) {
		return ErrCannotSave
	}
	w, err := s.beginImmediatePeerWrite(ctx)
	if err != nil {
		return err
	}
	defer w.rollback(context.Background())
	var prior string
	if e := w.conn.QueryRowContext(ctx, `SELECT import_id FROM dollcard_peer_imports WHERE doll_id=?`, dollID).Scan(&prior); e == nil {
		if prior == importID {
			return w.commit(ctx)
		}
		return ErrRestoreConflict
	} else if !errors.Is(e, sql.ErrNoRows) {
		return e
	}
	var count int
	for _, table := range []string{"peer_identities", "peer_relationships", "peer_primary_events", "peer_authority_decisions", "peer_authority_delegation_events", "peer_approval_consumptions"} {
		if e := w.conn.QueryRowContext(ctx, `SELECT count(*) FROM `+table+` WHERE doll_id=?`, dollID).Scan(&count); e != nil {
			return e
		}
		if count != 0 {
			return ErrRestoreConflict
		}
	}
	var existingSecrets []byte
	if err = w.conn.QueryRowContext(ctx, `SELECT secrets_json FROM dolls WHERE doll_id=?`, dollID).Scan(&existingSecrets); err != nil {
		return err
	}
	var current dollstate.Secrets
	if json.Unmarshal(existingSecrets, &current) != nil {
		return ErrCannotDecode
	}
	// Secrets use replace-only-on-empty semantics. An empty incoming section is
	// explicit state, not permission to erase destination knowledge. Identical
	// non-empty state is accepted for idempotent composition; every other
	// non-empty destination is a conflict.
	if len(current.Items) != 0 && (len(in.Secrets.Items) == 0 || !samePortableSecrets(current, in.Secrets)) {
		return ErrRestoreConflict
	}
	for _, id := range in.Identities {
		data, _ := json.Marshal(id)
		if _, err = w.conn.ExecContext(ctx, `INSERT INTO peer_identities(doll_id,peer_id,identity_json) VALUES(?,?,?)`, dollID, id.ID, data); err != nil {
			return mapPeerWriteError(err)
		}
	}
	for _, v := range in.Relationships {
		rj, _ := json.Marshal(v.Relationship)
		var dj any
		var dr uint64
		if v.Description != nil {
			dj, _ = json.Marshal(v.Description)
			dr = v.Description.Revision
		}
		var ended any
		if v.Relationship.EndedAt != nil {
			ended = v.Relationship.EndedAt.UTC().Format(time.RFC3339Nano)
		}
		if _, err = w.conn.ExecContext(ctx, `INSERT INTO peer_relationships(doll_id,peer_id,relationship_json,description_json,description_revision,state_revision,ended_at) VALUES(?,?,?,?,?,?,?)`, dollID, v.Relationship.PeerID, rj, dj, dr, v.Relationship.StateRevision, ended); err != nil {
			return err
		}
	}
	primary, err := peer.ReplayPrimary(in.PrimaryEvents)
	if err != nil {
		return err
	}
	orderedPrimary := append([]peer.PrimaryEvent(nil), in.PrimaryEvents...)
	sort.Slice(orderedPrimary, func(i, j int) bool {
		if !orderedPrimary[i].At.Equal(orderedPrimary[j].At) {
			return orderedPrimary[i].At.Before(orderedPrimary[j].At)
		}
		if orderedPrimary[i].TieBreaker != orderedPrimary[j].TieBreaker {
			return orderedPrimary[i].TieBreaker < orderedPrimary[j].TieBreaker
		}
		return orderedPrimary[i].EventID < orderedPrimary[j].EventID
	})
	for i, e := range orderedPrimary {
		data, _ := json.Marshal(e)
		if _, err = w.conn.ExecContext(ctx, `INSERT INTO peer_primary_events(doll_id,sequence,event_id,event_at,event_json) VALUES(?,?,?,?,?)`, dollID, i+1, e.EventID, e.At.UTC().Format(time.RFC3339Nano), data); err != nil {
			return err
		}
	}
	if len(in.PrimaryEvents) > 0 {
		data, _ := json.Marshal(primary)
		at := orderedPrimary[len(orderedPrimary)-1].At.UTC().Format(time.RFC3339Nano)
		if _, err = w.conn.ExecContext(ctx, `INSERT INTO peer_primary_state(doll_id,state_json,revision,last_event_id,last_event_at) VALUES(?,?,?,?,?)`, dollID, data, primary.Revision, primary.LastEventID, at); err != nil {
			return err
		}
	}
	if len(current.Items) == 0 {
		secrets, _ := json.Marshal(in.Secrets)
		if _, err = w.conn.ExecContext(ctx, `UPDATE dolls SET secrets_json=? WHERE doll_id=?`, secrets, dollID); err != nil {
			return err
		}
	}
	if !in.AuthorityHighWater.IsZero() {
		if _, err = w.conn.ExecContext(ctx, `INSERT INTO peer_authority_clock(doll_id,high_water_at) VALUES(?,?)`, dollID, in.AuthorityHighWater.UTC().Format(time.RFC3339Nano)); err != nil {
			return err
		}
	}
	quarantine := func(kind, id string, value any) error {
		data, e := json.Marshal(value)
		if e != nil {
			return e
		}
		_, e = w.conn.ExecContext(ctx, `INSERT INTO dollcard_unverified_records(doll_id,import_id,kind,record_id,record_json) VALUES(?,?,?,?,?)`, dollID, importID, kind, id, data)
		return e
	}
	for _, v := range in.Bindings {
		if err = quarantine("binding", v.BindingID, v); err != nil {
			return err
		}
	}
	for _, v := range in.Evidence {
		if err = quarantine("evidence", v.EvidenceID, v); err != nil {
			return err
		}
	}
	for _, v := range in.Credentials {
		if err = quarantine("credential", v.CredentialID, v); err != nil {
			return err
		}
	}
	for _, v := range in.AuthorityDecisions {
		if err = quarantine("authority", v.DecisionID, v); err != nil {
			return err
		}
	}
	for _, v := range in.DelegationEvents {
		if err = quarantine("delegation", v.EventID, v); err != nil {
			return err
		}
	}
	for _, v := range in.ApprovalConsumptions {
		if err = quarantine("consumption", v.ConsumptionID, v); err != nil {
			return err
		}
	}
	for _, v := range in.Quarantined {
		data, e := json.Marshal(v)
		if e != nil {
			return e
		}
		if _, e = w.conn.ExecContext(ctx, `INSERT INTO dollcard_unverified_records(doll_id,import_id,kind,record_id,record_json) VALUES(?,?,?,?,?)`, dollID, importID, v.Kind, v.RecordID, data); e != nil {
			return e
		}
	}
	// Resolution history is retained as opaque, untrusted provenance. It does
	// not populate dollcard_authority_resolutions on this destination.
	for _, v := range in.AuthorityResolutions {
		if v.RecordID == "" || (v.Resolution != "dismiss" && v.Resolution != "supersede") || v.ResolvedBy == "" || v.ResolvedAt.IsZero() {
			return ErrCannotDecode
		}
		id := v.RecordID + "@" + v.ResolvedAt.UTC().Format(time.RFC3339Nano)
		if err = quarantine("authority_resolution", id, v); err != nil {
			return err
		}
	}
	for i, v := range in.LegacyOwner {
		if err = quarantine("legacy_owner", fmt.Sprint(i), v); err != nil {
			return err
		}
	}
	if in.LegacyAuth.Token != "" || in.LegacyAuth.ExpiresAt != "" {
		if err = quarantine("legacy_auth", "auth", in.LegacyAuth); err != nil {
			return err
		}
	}
	if _, err = w.conn.ExecContext(ctx, `INSERT INTO dollcard_peer_imports(doll_id,import_id,report_json,created_at) VALUES(?,?,?,?)`, dollID, importID, report, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		return err
	}
	return w.commit(ctx)
}

func samePortableSecrets(left, right dollstate.Secrets) bool {
	if len(left.Items) != len(right.Items) {
		return false
	}
	items := make(map[string]dollstate.SecretItem, len(left.Items))
	for _, item := range left.Items {
		items[item.Key] = item
	}
	for _, item := range right.Items {
		if existing, ok := items[item.Key]; !ok || existing != item {
			return false
		}
	}
	return true
}
