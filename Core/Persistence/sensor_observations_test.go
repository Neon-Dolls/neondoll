package persistence

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	ws "github.com/Neon-Dolls/neondoll/DollLink/WebSocket"
	"github.com/Neon-Dolls/neondoll/DollState"
)

func testObservation() ws.SensorObservation {
	value := ws.SensorObservation{Version: 1, Type: "body.sensor.observation", ID: "event-1", BodyID: "untrusted", Sensor: "location.place", DeduplicationID: "event-1"}
	value.Payload.PlaceID = "place-1"
	value.Payload.PlaceName = "Home"
	value.Payload.Transition = "enter"
	value.Payload.ObservedAt = time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	value.Payload.AccuracyMeters = 4.5
	value.Payload.Latitude = 52.52
	value.Payload.Longitude = 13.405
	return value
}

func TestSensorObservationAdmissionSurvivesRestartAndDeduplicates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "core.db")
	firstStore, err := NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	first := firstStore.(ws.SensorObservationStore)
	doll := dollstate.NewDollState()
	doll.Identity = dollstate.Identity{DollID: "doll-1", CanonicalName: "Test Doll"}
	if err := firstStore.SaveDoll(context.Background(), &doll); err != nil {
		t.Fatal(err)
	}
	admission, err := first.AdmitSensorObservation(context.Background(), "body-1", testObservation())
	if err != nil || admission.Duplicate || admission.Delivered {
		t.Fatalf("first admission = %+v, %v", admission, err)
	}
	if err := first.CommitSensorObservation(context.Background(), "body-1", "event-1", "doll-1"); err != nil {
		t.Fatal(err)
	}
	delivered, err := firstStore.LoadDoll(context.Background(), "doll-1")
	if err != nil || len(delivered.Memories.Items) != 1 || delivered.Memories.Items[0].Kind != dollstate.KindObservation {
		t.Fatalf("delivered observation = %#v, %v", delivered, err)
	}
	var storedObservation ws.SensorObservation
	if err := json.Unmarshal([]byte(delivered.Memories.Items[0].Content), &storedObservation); err != nil ||
		storedObservation.Payload.PlaceName != "Home" || storedObservation.Payload.Latitude != 52.52 ||
		storedObservation.Payload.Longitude != 13.405 || storedObservation.Payload.Transition != "enter" ||
		storedObservation.Payload.AccuracyMeters != 4.5 || !storedObservation.Payload.ObservedAt.Equal(testObservation().Payload.ObservedAt) {
		t.Fatalf("structured Doll observation = %+v, %v", storedObservation, err)
	}
	if err := firstStore.Close(); err != nil {
		t.Fatal(err)
	}

	secondStore, err := NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer secondStore.Close()
	second := secondStore.(ws.SensorObservationStore)
	admission, err = second.AdmitSensorObservation(context.Background(), "body-1", testObservation())
	if err != nil || !admission.Duplicate || !admission.Delivered {
		t.Fatalf("retry admission = %+v, %v", admission, err)
	}
	if err := second.CommitSensorObservation(context.Background(), "body-1", "event-1", "doll-1"); err != nil {
		t.Fatal(err)
	}
	delivered, err = secondStore.LoadDoll(context.Background(), "doll-1")
	if err != nil || len(delivered.Memories.Items) != 1 {
		t.Fatalf("retry delivered observation count = %d, %v", len(delivered.Memories.Items), err)
	}
}

func TestSensorObservationRestartAcrossCompletionWindowDeliversOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "core.db")
	firstStore, err := NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	concrete := firstStore.(*store)
	doll := dollstate.NewDollState()
	doll.Identity = dollstate.Identity{DollID: "doll-1", CanonicalName: "Test Doll"}
	if err := firstStore.SaveDoll(context.Background(), &doll); err != nil {
		t.Fatal(err)
	}
	sensorStore := firstStore.(ws.SensorObservationStore)
	if _, err := sensorStore.AdmitSensorObservation(context.Background(), "body-1", testObservation()); err != nil {
		t.Fatal(err)
	}
	if _, err := concrete.db.Exec(`CREATE TRIGGER fail_sensor_completion BEFORE UPDATE OF delivered ON body_sensor_observations
		WHEN NEW.delivered = 1 BEGIN SELECT RAISE(FAIL, 'injected completion failure'); END`); err != nil {
		t.Fatal(err)
	}
	if err := sensorStore.CommitSensorObservation(context.Background(), "body-1", "event-1", "doll-1"); err == nil {
		t.Fatal("expected injected failure after downstream insert")
	}
	rolledBack, err := firstStore.LoadDoll(context.Background(), "doll-1")
	if err != nil || len(rolledBack.Memories.Items) != 0 {
		t.Fatalf("atomic rollback memories = %+v, %v", rolledBack.Memories.Items, err)
	}
	if _, err := concrete.db.Exec(`DROP TRIGGER fail_sensor_completion`); err != nil {
		t.Fatal(err)
	}
	if err := firstStore.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	retryStore := reopened.(ws.SensorObservationStore)
	retry, err := retryStore.AdmitSensorObservation(context.Background(), "body-1", testObservation())
	if err != nil || !retry.Duplicate || retry.Delivered {
		t.Fatalf("restart retry admission = %+v, %v", retry, err)
	}
	if err := retryStore.CommitSensorObservation(context.Background(), "body-1", "event-1", "doll-1"); err != nil {
		t.Fatal(err)
	}
	delivered, err := reopened.LoadDoll(context.Background(), "doll-1")
	if err != nil || len(delivered.Memories.Items) != 1 {
		t.Fatalf("restart delivery count = %d, %v", len(delivered.Memories.Items), err)
	}
}

func TestSensorObservationFailedHandoffRemainsRetryable(t *testing.T) {
	store, err := NewStore(filepath.Join(t.TempDir(), "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	sensorStore := store.(ws.SensorObservationStore)
	if _, err := sensorStore.AdmitSensorObservation(context.Background(), "body-1", testObservation()); err != nil {
		t.Fatal(err)
	}
	if err := sensorStore.CommitSensorObservation(context.Background(), "body-1", "event-1", "missing-doll"); err == nil {
		t.Fatal("expected downstream foreign-key failure")
	}
	retry, err := sensorStore.AdmitSensorObservation(context.Background(), "body-1", testObservation())
	if err != nil || !retry.Duplicate || retry.Delivered {
		t.Fatalf("failed handoff retry = %+v, %v", retry, err)
	}
	doll := dollstate.NewDollState()
	doll.Identity = dollstate.Identity{DollID: "doll-1", CanonicalName: "Test Doll"}
	if err := store.SaveDoll(context.Background(), &doll); err != nil {
		t.Fatal(err)
	}
	if err := sensorStore.CommitSensorObservation(context.Background(), "body-1", "event-1", "doll-1"); err != nil {
		t.Fatal(err)
	}
}

func TestSensorObservationPersistenceFailureDoesNotAdmit(t *testing.T) {
	store, err := NewStore(filepath.Join(t.TempDir(), "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	sensorStore := store.(ws.SensorObservationStore)
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := sensorStore.AdmitSensorObservation(context.Background(), "body-1", testObservation()); err == nil {
		t.Fatal("expected persistence failure")
	}
}
