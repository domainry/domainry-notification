package monitoring

import (
	"errors"
	"testing"
	"time"
)

func TestRuntimeStateRequiresAllPhysicalWorkerLanesAndRecordsProviderCalls(t *testing.T) {
	state := NewRuntimeState(2, true)
	state.SetWorkerLaneRunning("inbox", true)
	if snapshot := state.Snapshot(time.Now().UTC()); snapshot.WorkerRunning {
		t.Fatal("one of two physical worker lanes reported as fully running")
	}
	state.SetWorkerLaneRunning("delivery", true)
	state.RecordProviderCall(100*time.Millisecond, nil)
	state.RecordProviderCall(300*time.Millisecond, errors.New("provider unavailable"))
	snapshot := state.Snapshot(time.Now().UTC())
	if !snapshot.WorkerRunning || snapshot.WorkerSlots != 2 || snapshot.Provider.Total != 2 || snapshot.Provider.Failures != 1 || snapshot.Provider.LatencyTotal != 400*time.Millisecond {
		t.Fatalf("snapshot=%+v", snapshot)
	}
	state.SetWorkerLaneRunning("delivery", false)
	if state.Snapshot(time.Now().UTC()).WorkerRunning {
		t.Fatal("stopped delivery lane was not reflected")
	}
}
