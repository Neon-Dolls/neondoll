package pulse

import (
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/Neon-Dolls/neondoll/Core/Config"
	"github.com/Neon-Dolls/neondoll/pkg/logger"
)

func newIdentityTestRunner(now time.Time) *Runner {
	return NewRunner(config.PulseConfig{Enabled: true}, NewFakeClock(now), nil, logger.New(logger.ErrorLevel, nil), nil)
}

func evidenceForIdentity(id, kind, summary string, at time.Time, weight float64) ReflectiveEvidence {
	return ReflectiveEvidence{ID: id, Kind: kind, Summary: summary, OccurredAt: at, Weight: weight}
}

func TestAdmissionDeduplicationSurvivesCoalescingAndRestart(t *testing.T) {
	now := time.Unix(800, 0).UTC()
	runner := newIdentityTestRunner(now)
	var durable PulseCheckpoint
	runner.CheckpointWriter = func(checkpoint PulseCheckpoint) error { durable = checkpoint; return nil }
	a := evidenceForIdentity("a", "tool_failure", "same failure", now, .2)
	b := evidenceForIdentity("b", "tool_failure", "same failure", now.Add(time.Second), .2)
	if err := runner.RecordReflectiveEvidence(a); err != nil {
		t.Fatal(err)
	}
	if err := runner.RecordReflectiveEvidence(b); err != nil {
		t.Fatal(err)
	}
	before := runner.Snapshot()
	if len(before.ReflectiveEvidence) != 1 || before.ReflectiveEvidence[0].Count != 2 {
		t.Fatalf("coalesced=%+v", before.ReflectiveEvidence)
	}
	if err := runner.RecordReflectiveEvidence(b); err != nil {
		t.Fatal(err)
	}
	if after := runner.Snapshot(); !reflect.DeepEqual(before.ReflectiveEvidence, after.ReflectiveEvidence) || before.ReflectivePressure != after.ReflectivePressure {
		t.Fatalf("duplicate changed state: before=%+v after=%+v", before, after)
	}
	restarted := newIdentityTestRunner(now)
	restarted.RestoreFromCheckpoint(durable)
	restartedBefore := restarted.Snapshot()
	if err := restarted.RecordReflectiveEvidence(b); err != nil {
		t.Fatal(err)
	}
	if after := restarted.Snapshot(); !reflect.DeepEqual(restartedBefore.ReflectiveEvidence, after.ReflectiveEvidence) || restartedBefore.ReflectivePressure != after.ReflectivePressure {
		t.Fatalf("restart duplicate changed state: before=%+v after=%+v", restartedBefore, after)
	}
}

func TestAdmissionDeduplicationSurvivesOverflowAndSettlement(t *testing.T) {
	now := time.Unix(900, 0).UTC()
	runner := newIdentityTestRunner(now)
	for index := 0; index < MaxReflectiveEvidence; index++ {
		item := evidenceForIdentity(fmt.Sprintf("base-%d", index), "outcome", fmt.Sprintf("base outcome %d", index), now.Add(time.Duration(index)*time.Second), .2)
		if err := runner.RecordReflectiveEvidence(item); err != nil {
			t.Fatal(err)
		}
	}
	absorbed := evidenceForIdentity("absorbed", "outcome", "low significance overflow", now.Add(time.Hour), .01)
	if err := runner.RecordReflectiveEvidence(absorbed); err != nil {
		t.Fatal(err)
	}
	restarted := newIdentityTestRunner(now)
	restarted.RestoreFromCheckpoint(runner.ToCheckpoint())
	before := restarted.Snapshot()
	if err := restarted.RecordReflectiveEvidence(absorbed); err != nil {
		t.Fatal(err)
	}
	if after := restarted.Snapshot(); !reflect.DeepEqual(before.ReflectiveEvidence, after.ReflectiveEvidence) || before.ReflectivePressure != after.ReflectivePressure {
		t.Fatal("overflow replay inflated retained state")
	}

	standalone := newIdentityTestRunner(now)
	settled := evidenceForIdentity("settled", "outcome", "settled once", now, .2)
	if err := standalone.RecordReflectiveEvidence(settled); err != nil {
		t.Fatal(err)
	}
	reference := standalone.ReflectiveEvidence()[0]
	if err := standalone.SettleReflectiveEvidence([]EvidenceSettlement{{ID: reference.ID, Revision: reference.Revision, Disposition: EvidenceProcessed}}); err != nil {
		t.Fatal(err)
	}
	settledRestart := newIdentityTestRunner(now)
	settledRestart.RestoreFromCheckpoint(standalone.ToCheckpoint())
	if err := settledRestart.RecordReflectiveEvidence(settled); err != nil {
		t.Fatal(err)
	}
	if len(settledRestart.ReflectiveEvidence()) != 0 {
		t.Fatal("settled duplicate was admitted after restart inside the deduplication window")
	}
}

func TestAdmissionDeduplicationRollsBackAndRemainsBounded(t *testing.T) {
	now := time.Unix(1000, 0).UTC()
	runner := newIdentityTestRunner(now)
	item := evidenceForIdentity("retry-after-failure", "outcome", "commit me", now, .2)
	runner.CheckpointWriter = func(PulseCheckpoint) error { return errors.New("disk unavailable") }
	if err := runner.RecordReflectiveEvidence(item); err == nil {
		t.Fatal("failed persistence admitted evidence")
	}
	if len(runner.ToCheckpoint().ReflectiveAdmissions) != 0 {
		t.Fatal("failed persistence retained a deduplication receipt")
	}
	runner.CheckpointWriter = nil
	if err := runner.RecordReflectiveEvidence(item); err != nil || len(runner.ReflectiveEvidence()) != 1 {
		t.Fatalf("retry was incorrectly treated as duplicate: %v", err)
	}
	for index := 0; index < MaxReflectiveAdmissionHistory*2; index++ {
		item := evidenceForIdentity(fmt.Sprintf("bounded-%d", index), "outcome", fmt.Sprintf("bounded outcome %d", index), now.Add(time.Duration(index+1)*time.Second), .01)
		if err := runner.RecordReflectiveEvidence(item); err != nil {
			t.Fatal(err)
		}
	}
	if got := len(runner.ToCheckpoint().ReflectiveAdmissions); got != MaxReflectiveAdmissionHistory {
		t.Fatalf("admission history=%d", got)
	}
}

func TestEvidenceReferencesAreNeverReusedAcrossRecreationAndRestart(t *testing.T) {
	now := time.Unix(1100, 0).UTC()
	runner := newIdentityTestRunner(now)
	for index := 0; index <= MaxReflectiveEvidence; index++ {
		item := evidenceForIdentity(fmt.Sprintf("overflow-base-%d", index), "outcome", fmt.Sprintf("overflow %d", index), now.Add(time.Duration(index)*time.Second), .01)
		if err := runner.RecordReflectiveEvidence(item); err != nil {
			t.Fatal(err)
		}
	}
	firstOverflow := findEvidenceKind(t, runner.ReflectiveEvidence(), "overflow")
	oldSettlement := EvidenceSettlement{ID: firstOverflow.ID, Revision: firstOverflow.Revision, Disposition: EvidenceProcessed}
	if err := runner.SettleReflectiveEvidence([]EvidenceSettlement{oldSettlement}); err != nil {
		t.Fatal(err)
	}
	if err := runner.RecordReflectiveEvidence(evidenceForIdentity("refill", "outcome", "refill", now.Add(2*time.Hour), .01)); err != nil {
		t.Fatal(err)
	}
	if err := runner.RecordReflectiveEvidence(evidenceForIdentity("new-overflow", "outcome", "new overflow", now.Add(3*time.Hour), .01)); err != nil {
		t.Fatal(err)
	}
	secondOverflow := findEvidenceKind(t, runner.ReflectiveEvidence(), "overflow")
	if secondOverflow.Revision == firstOverflow.Revision {
		t.Fatalf("overflow reference reused: %+v %+v", firstOverflow, secondOverflow)
	}
	restarted := newIdentityTestRunner(now)
	restarted.RestoreFromCheckpoint(runner.ToCheckpoint())
	if err := restarted.SettleReflectiveEvidence([]EvidenceSettlement{oldSettlement}); err != nil {
		t.Fatal(err)
	}
	if current := findEvidenceKind(t, restarted.ReflectiveEvidence(), "overflow"); current.Revision != secondOverflow.Revision {
		t.Fatalf("delayed settlement removed recreated overflow: %+v", current)
	}
	currentOverflow := findEvidenceKind(t, restarted.ReflectiveEvidence(), "overflow")
	if err := restarted.RecordReflectiveEvidence(evidenceForIdentity("overflow-update", "outcome", "another displaced outcome", now.Add(4*time.Hour), .01)); err != nil {
		t.Fatal(err)
	}
	updatedOverflow := findEvidenceKind(t, restarted.ReflectiveEvidence(), "overflow")
	if updatedOverflow.Revision == currentOverflow.Revision {
		t.Fatal("overflow update reused its prior settlement reference")
	}
	if err := restarted.SettleReflectiveEvidence([]EvidenceSettlement{{ID: currentOverflow.ID, Revision: currentOverflow.Revision, Disposition: EvidenceProcessed}}); err != nil {
		t.Fatal(err)
	}
	if current := findEvidenceKind(t, restarted.ReflectiveEvidence(), "overflow"); current.Revision != updatedOverflow.Revision {
		t.Fatalf("stale concurrent settlement removed updated overflow: %+v", current)
	}

	ordinary := newIdentityTestRunner(now)
	original := evidenceForIdentity("reusable", "outcome", "ordinary", now, .02)
	if err := ordinary.RecordReflectiveEvidence(original); err != nil {
		t.Fatal(err)
	}
	first := ordinary.ReflectiveEvidence()[0]
	if err := ordinary.SettleReflectiveEvidence([]EvidenceSettlement{{ID: first.ID, Revision: first.Revision, Disposition: EvidenceProcessed}}); err != nil {
		t.Fatal(err)
	}
	for index := 0; index < MaxReflectiveAdmissionHistory; index++ {
		if err := ordinary.RecordReflectiveEvidence(evidenceForIdentity(fmt.Sprintf("expire-%d", index), "outcome", fmt.Sprintf("expire %d", index), now.Add(time.Duration(index+1)*time.Second), .01)); err != nil {
			t.Fatal(err)
		}
	}
	if err := ordinary.RecordReflectiveEvidence(original); err != nil {
		t.Fatal(err)
	}
	recreated := findEvidenceID(t, ordinary.ReflectiveEvidence(), original.ID)
	if recreated.Revision == first.Revision {
		t.Fatalf("ordinary reference reused: %+v %+v", first, recreated)
	}
	if err := ordinary.SettleReflectiveEvidence([]EvidenceSettlement{{ID: first.ID, Revision: first.Revision, Disposition: EvidenceProcessed}}); err != nil {
		t.Fatal(err)
	}
	if current := findEvidenceID(t, ordinary.ReflectiveEvidence(), original.ID); current.Revision != recreated.Revision {
		t.Fatal("delayed ordinary settlement removed recreated evidence")
	}
}

func findEvidenceKind(t *testing.T, items []ReflectiveEvidence, kind string) ReflectiveEvidence {
	t.Helper()
	for _, item := range items {
		if item.Kind == kind {
			return item
		}
	}
	t.Fatalf("evidence kind %q not found in %+v", kind, items)
	return ReflectiveEvidence{}
}

func findEvidenceID(t *testing.T, items []ReflectiveEvidence, id string) ReflectiveEvidence {
	t.Helper()
	for _, item := range items {
		if item.ID == id {
			return item
		}
	}
	t.Fatalf("evidence ID %q not found in %+v", id, items)
	return ReflectiveEvidence{}
}
