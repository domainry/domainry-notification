package monitoring

import (
	"context"
	"fmt"
	"math"
	"time"

	monitoringcontract "github.com/domainry/domainry-monitoring-sdk/contract"
	monitoringmodulehost "github.com/domainry/domainry-monitoring-sdk/modulehost"
	"github.com/domainry/domainry-notification/internal/monitoringmodel"
)

const (
	ownerNotification           = "notification"
	capacityProviderQuota       = "notification.provider_quota"
	capacityWorkerSlots         = "notification.worker_slots"
	queueDelivery               = "notification.delivery"
	dependencyProvider          = "notification.provider"
	sloDeliveryCompletion       = "notification.delivery_completion"
	controlPause                = "notification.pause"
	controlRedrive              = "notification.redrive"
	controlResume               = "notification.resume"
	freshnessSeconds      int64 = 30
)

type PersistenceSource interface {
	NotificationMonitoringSnapshot(context.Context, time.Time) (monitoringmodel.PersistenceSnapshot, error)
}

type TraceDetailSource interface {
	NotificationTraceDetail(context.Context, monitoringcontract.TraceDetailRequest, monitoringcontract.TraceDetailPrincipal) (monitoringcontract.TraceDetail, error)
}

type Sources struct {
	Persistence PersistenceSource
	Runtime     func() monitoringmodel.RuntimeSnapshot
}

type Provider struct {
	sources    Sources
	descriptor monitoringcontract.OwnerDescriptor
	now        func() time.Time
}

func NewProvider(sources Sources, topology string) (*Provider, error) {
	if sources.Persistence == nil {
		return nil, fmt.Errorf("Notification monitoring persistence source is required")
	}
	if topology != "module" && topology != "saas" {
		return nil, fmt.Errorf("Notification monitoring topology %q is invalid", topology)
	}
	descriptor := monitoringcontract.SealOwnerDescriptor(monitoringcontract.OwnerDescriptor{
		Owner: ownerNotification, Module: ownerNotification, Service: "domainry-notification", Topology: topology, FreshnessSeconds: freshnessSeconds,
		CapacityKeys: []string{capacityProviderQuota, capacityWorkerSlots}, QueueKeys: []string{queueDelivery},
		DependencyKeys: []string{dependencyProvider}, SLOKeys: []string{sloDeliveryCompletion},
		ControlKeys: []string{controlPause, controlRedrive, controlResume},
	})
	return &Provider{sources: sources, descriptor: descriptor, now: func() time.Time { return time.Now().UTC() }}, nil
}

func (provider *Provider) Descriptor() monitoringcontract.OwnerDescriptor { return provider.descriptor }

func (provider *Provider) ResolveTraceDetail(ctx context.Context, request monitoringcontract.TraceDetailRequest, principal monitoringcontract.TraceDetailPrincipal) (monitoringcontract.TraceDetail, error) {
	if err := request.Validate(); err != nil || request.Owner != ownerNotification {
		return monitoringcontract.TraceDetail{}, monitoringcontract.NewTraceDetailError(monitoringcontract.TraceDetailErrorInvalid, err)
	}
	if err := principal.Validate(); err != nil {
		return monitoringcontract.TraceDetail{}, monitoringcontract.NewTraceDetailError(monitoringcontract.TraceDetailErrorDenied, err)
	}
	source, ok := provider.sources.Persistence.(TraceDetailSource)
	if !ok || source == nil {
		return monitoringcontract.TraceDetail{}, monitoringcontract.NewTraceDetailError(monitoringcontract.TraceDetailErrorUnavailable, nil)
	}
	detail, err := source.NotificationTraceDetail(ctx, request, principal)
	if err != nil {
		return monitoringcontract.TraceDetail{}, err
	}
	if err := detail.ValidateFor(request); err != nil {
		return monitoringcontract.TraceDetail{}, monitoringcontract.NewTraceDetailError(monitoringcontract.TraceDetailErrorUnavailable, err)
	}
	return detail, nil
}

func (provider *Provider) Observe(ctx context.Context) (monitoringcontract.OwnerObservation, error) {
	observedAt := provider.now().UTC()
	persistence, err := provider.sources.Persistence.NotificationMonitoringSnapshot(ctx, observedAt)
	if err != nil {
		return monitoringcontract.OwnerObservation{}, err
	}
	runtime := monitoringmodel.RuntimeSnapshot{}
	if provider.sources.Runtime != nil {
		runtime = provider.sources.Runtime()
	}
	observation := monitoringcontract.OwnerObservation{
		Descriptor: provider.descriptor, ObservedAt: observedAt,
		Capacities: []monitoringcontract.CapacityObservation{providerQuota(runtime), workerCapacity(persistence, runtime, observedAt)},
		Queues:     []monitoringcontract.QueueObservation{deliveryQueue(persistence, observedAt)},
		Dependencies: []monitoringcontract.DependencyObservation{
			providerDependency(runtime, observedAt),
		},
		SLOInputs: []monitoringcontract.SLOInput{deliveryCompletionSLO(persistence, observedAt)},
		Controls: []monitoringcontract.ControlDescriptor{
			{Key: controlPause, Label: "Pause Notification delivery", Effect: "write", Risk: "medium", Permission: "notification.operations.pause"},
			{Key: controlRedrive, Label: "Redrive Notification dead letters", Effect: "write", Risk: "high", Permission: "notification.operations.redrive"},
			{Key: controlResume, Label: "Resume Notification delivery", Effect: "write", Risk: "medium", Permission: "notification.operations.resume"},
		},
	}
	observation.Status = notificationStatus(observation)
	return observation.Normalize(), nil
}

func providerQuota(runtime monitoringmodel.RuntimeSnapshot) monitoringcontract.CapacityObservation {
	if !runtime.ProviderConfigured {
		return notConfiguredCapacity(capacityProviderQuota, "provider_quota", "requests", "notification.provider_quota")
	}
	return unknownCapacity(capacityProviderQuota, "provider_quota", "requests", "notification.provider_quota", "notification_provider_quota_not_exposed")
}

func workerCapacity(snapshot monitoringmodel.PersistenceSnapshot, runtime monitoringmodel.RuntimeSnapshot, observedAt time.Time) monitoringcontract.CapacityObservation {
	if runtime.WorkerSlots <= 0 {
		return notConfiguredCapacity(capacityWorkerSlots, "concurrency", "workers", "notification.worker_slots")
	}
	if !runtime.WorkerRunning {
		return unknownCapacity(capacityWorkerSlots, "concurrency", "workers", "notification.worker_slots", "notification_worker_not_running")
	}
	current := snapshot.InboxLocalLive + snapshot.DeliveryLocalLive
	return boundedCapacity(capacityWorkerSlots, "concurrency", "notification_local_leases", "workers", "notification.worker_slots", observedAt, float64(current), float64(runtime.WorkerSlots), .70, .90)
}

func deliveryQueue(snapshot monitoringmodel.PersistenceSnapshot, observedAt time.Time) monitoringcontract.QueueObservation {
	depth := snapshot.InboxQueued + snapshot.InboxExpired + snapshot.InboxDeadLetters + snapshot.DeliveryQueued + snapshot.DeliveryExpired + snapshot.DeliveryDeadLetters
	windowSeconds := monitoringmodel.ObservationWindow.Seconds()
	arrivalRate := float64(snapshot.Arrivals) / windowSeconds
	completionRate := float64(snapshot.Completions) / windowSeconds
	state := monitoringcontract.QueueStateStable
	switch {
	case snapshot.InboxExpired+snapshot.InboxDeadLetters+snapshot.DeliveryExpired+snapshot.DeliveryDeadLetters > 0:
		state = monitoringcontract.QueueStateNotConverging
	case depth > 0 && arrivalRate > completionRate:
		state = monitoringcontract.QueueStateGrowing
	case depth > 0 && completionRate > arrivalRate:
		state = monitoringcontract.QueueStateConverging
	}
	out := monitoringcontract.QueueObservation{
		Key: queueDelivery, Owner: ownerNotification,
		Meta:  monitoringcontract.AvailableMeta(observedAt, "notification_pipeline_work", "work_items", int64(windowSeconds)),
		Depth: monitoringcontract.Number(float64(depth)), ArrivalRate: monitoringcontract.Number(arrivalRate), CompletionRate: monitoringcontract.Number(completionRate),
		CapacityKey: capacityWorkerSlots, State: state,
	}
	if !snapshot.OldestRecoveryAt.IsZero() {
		out.OldestAgeSeconds = monitoringcontract.Number(math.Max(observedAt.Sub(snapshot.OldestRecoveryAt).Seconds(), 0))
	}
	if depth > 0 && completionRate > arrivalRate {
		out.DrainETASeconds = monitoringcontract.Number(float64(depth) / (completionRate - arrivalRate))
	}
	return out
}

func providerDependency(runtime monitoringmodel.RuntimeSnapshot, observedAt time.Time) monitoringcontract.DependencyObservation {
	if !runtime.ProviderConfigured {
		return monitoringcontract.DependencyObservation{Key: dependencyProvider, Owner: ownerNotification, Kind: "delivery_gateway", Required: true, Meta: monitoringcontract.NotConfiguredMeta("notification_delivery_gateway", "state"), State: monitoringcontract.DependencyNotConfigured}
	}
	window := runtime.Provider.Window
	if window <= 0 {
		window = monitoringmodel.ObservationWindow
	}
	out := monitoringcontract.DependencyObservation{
		Key: dependencyProvider, Owner: ownerNotification, Kind: "delivery_gateway", Required: true,
		Meta: monitoringcontract.AvailableMeta(observedAt, "notification_provider_calls", "state", int64(window.Seconds())), State: monitoringcontract.DependencyAvailable,
	}
	if runtime.Provider.Total > 0 {
		ratio := float64(runtime.Provider.Failures) / float64(runtime.Provider.Total)
		out.ErrorRatio = monitoringcontract.Number(ratio)
		out.LatencySeconds = monitoringcontract.Number(runtime.Provider.LatencyTotal.Seconds() / float64(runtime.Provider.Total))
		if ratio > .01 {
			out.State = monitoringcontract.DependencyDegraded
		}
	}
	return out
}

func deliveryCompletionSLO(snapshot monitoringmodel.PersistenceSnapshot, observedAt time.Time) monitoringcontract.SLOInput {
	return monitoringcontract.SLOInput{
		Key: sloDeliveryCompletion, Owner: ownerNotification,
		Meta:      monitoringcontract.AvailableMeta(observedAt, "notification_delivery_terminal_states", "deliveries", int64(monitoringmodel.ObservationWindow.Seconds())),
		Objective: monitoringcontract.Number(.99), Total: monitoringcontract.Number(float64(snapshot.DeliveryTotal)),
		Good: monitoringcontract.Number(float64(snapshot.DeliveryGood)), Bad: monitoringcontract.Number(float64(snapshot.DeliveryBad)),
	}
}

func boundedCapacity(key, kind, source, unit, profile string, observedAt time.Time, current, limit, warning, critical float64) monitoringcontract.CapacityObservation {
	state := monitoringcontract.CapacityStateNormal
	ratio := current / limit
	if ratio >= 1 {
		state = monitoringcontract.CapacityStateExhausted
	} else if ratio >= critical {
		state = monitoringcontract.CapacityStateCritical
	} else if ratio >= warning {
		state = monitoringcontract.CapacityStateWarning
	}
	return monitoringcontract.CapacityObservation{Key: key, Owner: ownerNotification, ResourceKind: kind, Meta: monitoringcontract.AvailableMeta(observedAt, source, unit, 0), Current: monitoringcontract.Number(current), ConfiguredLimit: monitoringcontract.Number(limit), State: state, ThresholdProfile: profile}
}

func unknownCapacity(key, kind, unit, profile, code string) monitoringcontract.CapacityObservation {
	return monitoringcontract.CapacityObservation{Key: key, Owner: ownerNotification, ResourceKind: kind, Meta: monitoringcontract.UnknownMeta("notification_snapshot", unit, code), State: monitoringcontract.CapacityStateUnknown, ThresholdProfile: profile}
}

func notConfiguredCapacity(key, kind, unit, profile string) monitoringcontract.CapacityObservation {
	return monitoringcontract.CapacityObservation{Key: key, Owner: ownerNotification, ResourceKind: kind, Meta: monitoringcontract.NotConfiguredMeta("notification_snapshot", unit), State: monitoringcontract.CapacityStateUnknown, ThresholdProfile: profile}
}

func notificationStatus(observation monitoringcontract.OwnerObservation) monitoringcontract.OwnerStatus {
	status := monitoringcontract.OwnerStatusHealthy
	for _, dependency := range observation.Dependencies {
		if dependency.Required && dependency.State == monitoringcontract.DependencyUnavailable {
			return monitoringcontract.OwnerStatusUnavailable
		}
		if dependency.Required && dependency.State != monitoringcontract.DependencyAvailable && dependency.State != monitoringcontract.DependencyNotConfigured {
			status = monitoringcontract.OwnerStatusDegraded
		}
	}
	for _, capacity := range observation.Capacities {
		if (capacity.Meta.Availability == monitoringcontract.AvailabilityUnknown && capacity.Key == capacityWorkerSlots) || capacity.State == monitoringcontract.CapacityStateWarning || capacity.State == monitoringcontract.CapacityStateCritical || capacity.State == monitoringcontract.CapacityStateExhausted {
			status = monitoringcontract.OwnerStatusDegraded
		}
	}
	for _, queue := range observation.Queues {
		if queue.State == monitoringcontract.QueueStateGrowing || queue.State == monitoringcontract.QueueStateNotConverging {
			status = monitoringcontract.OwnerStatusDegraded
		}
	}
	for _, slo := range observation.SLOInputs {
		if slo.Total != nil && slo.Bad != nil && *slo.Total > 0 && *slo.Bad / *slo.Total > .01 {
			status = monitoringcontract.OwnerStatusDegraded
		}
	}
	return status
}

var _ monitoringmodulehost.Provider = (*Provider)(nil)
var _ monitoringmodulehost.TraceDetailResolver = (*Provider)(nil)
