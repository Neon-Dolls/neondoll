package pulse

import (
	"context"
	"errors"
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/Neon-Dolls/neondoll/Core/Config"
	"github.com/Neon-Dolls/neondoll/pkg/logger"
)

type reflectiveMind struct {
	outcome WakeOutcome
	err     error
	wake    PulseWake
}

func (mind *reflectiveMind) EnterPulseWake(context.Context, PulseWake) error { return mind.err }
func (mind *reflectiveMind) EnterPulseWakeWithOutcome(_ context.Context, wake PulseWake) (WakeOutcome, error) {
	mind.wake = wake
	return mind.outcome, mind.err
}

func TestReflectivePressureIsDistinctDeterministicActivation(t *testing.T) {
	now := time.Unix(100, 0).UTC()
	snapshot := EvaluateSignals(now, config.PulseConfig{Enabled: true}, PulseSnapshot{ReflectivePressure: 0.4}, nil, InhibitionInputs{})
	if snapshot.Reflective != 0.4 || snapshot.Idle != 0 || len(snapshot.Subjects) != 0 {
		t.Fatalf("snapshot = %+v", snapshot)
	}
	pressure, effective, signals, _ := EvaluatePressure(snapshot)
	if pressure != 0.4 || effective != 0.4 || len(signals) != 1 || signals[0] != 0.4 {
		t.Fatalf("pressure=%v effective=%v signals=%v", pressure, effective, signals)
	}
}

func TestRunnerAccumulatesAndExplicitlySettlesReflectivePressure(t *testing.T) {
	runner := NewRunner(config.PulseConfig{Enabled: true}, NewFakeClock(time.Unix(100, 0)), nil, logger.New(logger.ErrorLevel, nil), nil)
	runner.AddReflectivePressure(0.25)
	runner.AddReflectivePressure(0.5)
	want := 1 - (1-0.25)*(1-0.5)
	if got := runner.Snapshot().ReflectivePressure; math.Abs(got-want) > 1e-9 {
		t.Fatalf("pressure = %v, want %v", got, want)
	}
	runner.SettleReflectivePressure(0.2)
	if got := runner.Snapshot().ReflectivePressure; math.Abs(got-(want-0.2)) > 1e-9 {
		t.Fatalf("settled pressure = %v", got)
	}
}

func TestReflectivePressureSurvivesCheckpointWithoutForcingReflection(t *testing.T) {
	clock := NewFakeClock(time.Unix(100, 0))
	runner := NewRunner(config.PulseConfig{Enabled: true}, clock, nil, logger.New(logger.ErrorLevel, nil), nil)
	runner.AddReflectivePressure(0.6)
	checkpoint := runner.ToCheckpoint()
	restarted := NewRunner(config.PulseConfig{Enabled: true}, clock, nil, logger.New(logger.ErrorLevel, nil), nil)
	restarted.RestoreFromCheckpoint(checkpoint)
	if got := restarted.Snapshot().ReflectivePressure; got != 0.6 {
		t.Fatalf("restored pressure = %v", got)
	}
	// Restoring operational pressure reconstructs an opportunity input only;
	// no Reflection entry point or inference is invoked by restoration.
	if restarted.CognitionRunActive() {
		t.Fatal("checkpoint restoration started cognition")
	}
}

func TestReflectiveEvidenceIsDurableBoundedAndTransactional(t *testing.T) {
	now := time.Unix(100, 0).UTC()
	runner := NewRunner(config.PulseConfig{Enabled: true}, NewFakeClock(now), nil, logger.New(logger.ErrorLevel, nil), nil)
	var durable PulseCheckpoint
	runner.CheckpointWriter = func(cp PulseCheckpoint) error { durable = cp; return nil }
	evidence := ReflectiveEvidence{ID: "outcome-1", Kind: "tool_failure", Summary: "runtime.info failed", OccurredAt: now, Weight: .35}
	if err := runner.RecordReflectiveEvidence(evidence); err != nil {
		t.Fatal(err)
	}
	if len(durable.ReflectiveEvidence) != 1 || durable.ReflectivePressure != .35 {
		t.Fatalf("checkpoint=%+v", durable)
	}
	if err := runner.RecordReflectiveEvidence(evidence); err != nil || len(runner.Snapshot().ReflectiveEvidence) != 1 {
		t.Fatalf("idempotent record: %v %+v", err, runner.Snapshot())
	}

	restarted := NewRunner(config.PulseConfig{Enabled: true}, NewFakeClock(now), nil, logger.New(logger.ErrorLevel, nil), nil)
	restarted.RestoreFromCheckpoint(durable)
	if len(restarted.Snapshot().ReflectiveEvidence) != 1 {
		t.Fatal("restart lost evidence")
	}
	restarted.CheckpointWriter = func(PulseCheckpoint) error { return errors.New("disk unavailable") }
	if err := restarted.RecordReflectiveEvidence(ReflectiveEvidence{ID: "outcome-2", Kind: "tool_success", Summary: "completed", OccurredAt: now, Weight: .1}); err == nil {
		t.Fatal("persistence failure accepted")
	}
	if got := restarted.Snapshot(); len(got.ReflectiveEvidence) != 1 || got.ReflectivePressure != .35 {
		t.Fatalf("failed persistence mutated state: %+v", got)
	}
	if err := restarted.SettleReflectiveEvidence([]string{"outcome-1"}); err == nil {
		t.Fatal("settlement persistence failure accepted")
	}
	if got := restarted.Snapshot(); len(got.ReflectiveEvidence) != 1 || got.ReflectivePressure != .35 {
		t.Fatalf("failed settlement discarded evidence: %+v", got)
	}
}

func TestPulseSettlesEvidenceOnlyAfterReflection(t *testing.T) {
	now := time.Unix(100, 0).UTC()
	evidence := ReflectiveEvidence{ID: "experience", Kind: "outcome", Summary: "unexpected outcome", OccurredAt: now, Weight: .6}
	opp := OpportunitySnapshot{Opportunity: true, Pressure: .6, EffectivePressure: .6, ReflectivePressure: .6}
	for _, test := range []struct {
		name      string
		outcome   WakeOutcome
		err       error
		remaining int
	}{
		{"declined", WakeOutcome{}, nil, 1},
		{"failed", WakeOutcome{}, errors.New("inference unavailable"), 1},
		{"reflected", WakeOutcome{ReflectedEvidenceIDs: []string{"experience"}}, nil, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			mind := &reflectiveMind{outcome: test.outcome, err: test.err}
			runner := NewRunner(config.PulseConfig{Enabled: true}, NewFakeClock(now), nil, logger.New(logger.ErrorLevel, nil), mind)
			if err := runner.RecordReflectiveEvidence(evidence); err != nil {
				t.Fatal(err)
			}
			err := runner.admitPulseWake(now, opp)
			if (test.err == nil) != (err == nil) {
				t.Fatalf("error=%v", err)
			}
			if got := len(runner.Snapshot().ReflectiveEvidence); got != test.remaining {
				t.Fatalf("remaining=%d", got)
			}
			if len(mind.wake.ReflectiveEvidence) != 1 {
				t.Fatal("wake did not include evidence")
			}
		})
	}
}

func TestReflectiveEvidenceCapacityNeverSilentlyDropsHistory(t *testing.T) {
	now := time.Unix(200, 0).UTC()
	runner := NewRunner(config.PulseConfig{Enabled: true}, NewFakeClock(now), nil, logger.New(logger.ErrorLevel, nil), nil)
	for index := 0; index < MaxReflectiveEvidence; index++ {
		item := ReflectiveEvidence{ID: fmt.Sprintf("evidence-%d", index), Kind: "outcome", Summary: "bounded", OccurredAt: now, Weight: .01}
		if err := runner.RecordReflectiveEvidence(item); err != nil {
			t.Fatalf("record %d: %v", index, err)
		}
	}
	err := runner.RecordReflectiveEvidence(ReflectiveEvidence{ID: "overflow", Kind: "outcome", Summary: "must not replace history", OccurredAt: now, Weight: .01})
	if !errors.Is(err, ErrReflectiveEvidenceFull) || len(runner.Snapshot().ReflectiveEvidence) != MaxReflectiveEvidence {
		t.Fatalf("error=%v evidence=%d", err, len(runner.Snapshot().ReflectiveEvidence))
	}
}
