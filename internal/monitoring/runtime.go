package monitoring

import (
	"sync"
	"time"

	"github.com/domainry/domainry-notification/internal/monitoringmodel"
)

type providerBucket struct {
	minute       int64
	total        int64
	failures     int64
	latencyNanos int64
}

// RuntimeState is process-local execution evidence shared by the provider and
// the actual worker/dispatcher lifecycle. It never contains recipient, event,
// delivery, connection, or payload dimensions.
type RuntimeState struct {
	mu                 sync.Mutex
	workerSlots        int64
	providerConfigured bool
	lanes              map[string]bool
	buckets            [6]providerBucket
}

func NewRuntimeState(workerSlots int64, providerConfigured bool) *RuntimeState {
	return &RuntimeState{workerSlots: workerSlots, providerConfigured: providerConfigured, lanes: map[string]bool{}}
}

func (state *RuntimeState) SetWorkerLaneRunning(lane string, running bool) {
	if state == nil || lane == "" {
		return
	}
	state.mu.Lock()
	state.lanes[lane] = running
	state.mu.Unlock()
}

func (state *RuntimeState) RecordProviderCall(duration time.Duration, err error) {
	if state == nil {
		return
	}
	now := time.Now().UTC()
	minute := now.Unix() / 60
	index := int(minute % int64(len(state.buckets)))
	state.mu.Lock()
	bucket := &state.buckets[index]
	if bucket.minute != minute {
		*bucket = providerBucket{minute: minute}
	}
	bucket.total++
	bucket.latencyNanos += duration.Nanoseconds()
	if err != nil {
		bucket.failures++
	}
	state.mu.Unlock()
}

func (state *RuntimeState) Snapshot(now time.Time) monitoringmodel.RuntimeSnapshot {
	if state == nil {
		return monitoringmodel.RuntimeSnapshot{}
	}
	cutoffMinute := now.UTC().Add(-monitoringmodel.ObservationWindow).Unix() / 60
	state.mu.Lock()
	defer state.mu.Unlock()
	out := monitoringmodel.RuntimeSnapshot{
		WorkerSlots: state.workerSlots, ProviderConfigured: state.providerConfigured,
		Provider: monitoringmodel.ProviderSnapshot{Window: monitoringmodel.ObservationWindow},
	}
	running := int64(0)
	for _, lane := range state.lanes {
		if lane {
			running++
		}
	}
	out.WorkerRunning = state.workerSlots > 0 && running >= state.workerSlots
	for _, bucket := range state.buckets {
		if bucket.minute < cutoffMinute {
			continue
		}
		out.Provider.Total += bucket.total
		out.Provider.Failures += bucket.failures
		out.Provider.LatencyTotal += time.Duration(bucket.latencyNanos)
	}
	return out
}
