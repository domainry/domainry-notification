package monitoring

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	monitoringcontract "github.com/domainry/domainry-monitoring-sdk/contract"
	"github.com/domainry/domainry-notification/internal/monitoringmodel"
)

type persistenceStub struct {
	snapshot monitoringmodel.PersistenceSnapshot
}

func (stub persistenceStub) NotificationMonitoringSnapshot(context.Context, time.Time) (monitoringmodel.PersistenceSnapshot, error) {
	return stub.snapshot, nil
}

type traceDetailPersistenceStub struct {
	persistenceStub
	request   monitoringcontract.TraceDetailRequest
	principal monitoringcontract.TraceDetailPrincipal
}

func (stub *traceDetailPersistenceStub) NotificationTraceDetail(_ context.Context, request monitoringcontract.TraceDetailRequest, principal monitoringcontract.TraceDetailPrincipal) (monitoringcontract.TraceDetail, error) {
	stub.request, stub.principal = request, principal
	content := json.RawMessage(`{"status":"planned"}`)
	digest := sha256.Sum256(content)
	return monitoringcontract.TraceDetail{
		ContractVersion: monitoringcontract.TraceDetailContractVersion,
		Owner:           request.Owner, OwnerExecutionID: request.OwnerExecutionID, ContentReference: request.ContentReference,
		SpanKind: request.SpanKind, Title: "Notification delivery", Redacted: true, RetrievedAt: time.Now().UTC(),
		Sections: []monitoringcontract.TraceDetailSection{{
			Key: "state", Label: "State", MediaType: monitoringcontract.TraceDetailMediaTypeJSON, Content: content,
			PayloadSHA256: hex.EncodeToString(digest[:]), OriginalBytes: int64(len(content)),
		}},
	}, nil
}

func TestProviderDeclaresExactNotificationInventoryAndUnknownQuota(t *testing.T) {
	now := time.Date(2026, 11, 30, 8, 0, 0, 0, time.UTC)
	provider, err := NewProvider(Sources{
		Persistence: persistenceStub{snapshot: monitoringmodel.PersistenceSnapshot{
			InboxQueued: 3, InboxExpired: 1, DeliveryDeadLetters: 1, OldestRecoveryAt: now.Add(-2 * time.Minute),
			Arrivals: 9, Completions: 5, DeliveryTotal: 4, DeliveryGood: 3, DeliveryBad: 1,
		}},
		Runtime: func() monitoringmodel.RuntimeSnapshot {
			return monitoringmodel.RuntimeSnapshot{WorkerRunning: true, WorkerSlots: 2, ProviderConfigured: true, Provider: monitoringmodel.ProviderSnapshot{Window: 5 * time.Minute, Total: 10, Failures: 1, LatencyTotal: time.Second}}
		},
	}, "module")
	if err != nil {
		t.Fatal(err)
	}
	provider.now = func() time.Time { return now }
	descriptor := provider.Descriptor()
	if !reflect.DeepEqual(descriptor.CapacityKeys, []string{capacityProviderQuota, capacityWorkerSlots}) || !reflect.DeepEqual(descriptor.QueueKeys, []string{queueDelivery}) || !reflect.DeepEqual(descriptor.DependencyKeys, []string{dependencyProvider}) || !reflect.DeepEqual(descriptor.SLOKeys, []string{sloDeliveryCompletion}) || !reflect.DeepEqual(descriptor.ControlKeys, []string{controlPause, controlRedrive, controlResume}) {
		t.Fatalf("unexpected descriptor inventory: %+v", descriptor)
	}
	observation, err := provider.Observe(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := observation.Validate(); err != nil {
		t.Fatalf("invalid observation: %v\n%+v", err, observation)
	}
	quota := capacity(observation, capacityProviderQuota)
	if quota.Meta.Availability != monitoringcontract.AvailabilityUnknown || quota.Meta.ErrorCode != "notification_provider_quota_not_exposed" || quota.Current != nil || quota.ConfiguredLimit != nil {
		t.Fatalf("provider quota must remain explicit unknown: %+v", quota)
	}
	workers := capacity(observation, capacityWorkerSlots)
	if workers.Current == nil || *workers.Current != 0 || workers.ConfiguredLimit == nil || *workers.ConfiguredLimit != 2 {
		t.Fatalf("worker capacity=%+v", workers)
	}
	queue := observation.Queues[0]
	if queue.Depth == nil || *queue.Depth != 5 || queue.State != monitoringcontract.QueueStateNotConverging {
		t.Fatalf("delivery queue=%+v", queue)
	}
	if observation.Dependencies[0].State != monitoringcontract.DependencyDegraded || observation.Status != monitoringcontract.OwnerStatusDegraded {
		t.Fatalf("dependency=%+v status=%s", observation.Dependencies[0], observation.Status)
	}
}

func TestProviderDoesNotReportKnownZeroWhenWorkerLifecycleIsMissing(t *testing.T) {
	provider, err := NewProvider(Sources{
		Persistence: persistenceStub{},
		Runtime: func() monitoringmodel.RuntimeSnapshot {
			return monitoringmodel.RuntimeSnapshot{WorkerSlots: 2, ProviderConfigured: false}
		},
	}, "module")
	if err != nil {
		t.Fatal(err)
	}
	observation, err := provider.Observe(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	workers := capacity(observation, capacityWorkerSlots)
	if workers.Meta.Availability != monitoringcontract.AvailabilityUnknown || workers.Meta.ErrorCode != "notification_worker_not_running" || workers.Current != nil {
		t.Fatalf("stopped worker must be unknown: %+v", workers)
	}
	if capacity(observation, capacityProviderQuota).Meta.Availability != monitoringcontract.AvailabilityNotConfigured || observation.Dependencies[0].State != monitoringcontract.DependencyNotConfigured {
		t.Fatalf("unconfigured provider facts=%+v", observation)
	}
}

func TestProviderRoutesTraceDetailOnlyToNotificationSource(t *testing.T) {
	source := &traceDetailPersistenceStub{}
	provider, err := NewProvider(Sources{Persistence: source}, "module")
	if err != nil {
		t.Fatal(err)
	}
	attempt := 1
	request := monitoringcontract.TraceDetailRequest{
		ContractVersion: monitoringcontract.TraceDetailContractVersion, Owner: ownerNotification, OwnerExecutionID: "delivery-1",
		ContentReference: "delivery:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		SpanKind:         "notification", OperationKey: "notification.delivery.dispatch", Attempt: &attempt,
	}
	principal := monitoringcontract.TraceDetailPrincipal{WorkspaceID: "workspace-a", SubjectID: "operator", RequestID: "0123456789abcdef0123456789abcdef"}
	detail, err := provider.ResolveTraceDetail(t.Context(), request, principal)
	if err != nil || detail.OwnerExecutionID != request.OwnerExecutionID {
		t.Fatalf("detail=%+v err=%v", detail, err)
	}
	if source.request != request || source.principal != principal {
		t.Fatalf("source request=%+v principal=%+v", source.request, source.principal)
	}
	request.Owner = "scheduler"
	if _, err = provider.ResolveTraceDetail(t.Context(), request, principal); monitoringcontract.TraceDetailErrorCodeOf(err) != monitoringcontract.TraceDetailErrorInvalid {
		t.Fatalf("foreign owner err=%v", err)
	}
}

func capacity(observation monitoringcontract.OwnerObservation, key string) monitoringcontract.CapacityObservation {
	for _, item := range observation.Capacities {
		if item.Key == key {
			return item
		}
	}
	return monitoringcontract.CapacityObservation{}
}
