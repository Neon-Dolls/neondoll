package persistence

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	ws "github.com/Neon-Dolls/neondoll/DollLink/WebSocket"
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
	admission, err := first.AdmitSensorObservation(context.Background(), "body-1", testObservation())
	if err != nil || admission.Duplicate || admission.Delivered {
		t.Fatalf("first admission = %+v, %v", admission, err)
	}
	if err := first.MarkSensorObservationDelivered(context.Background(), "body-1", "event-1"); err != nil {
		t.Fatal(err)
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
