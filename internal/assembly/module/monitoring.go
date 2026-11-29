package module

import (
	"context"
	"time"

	monitoringmodulehost "github.com/domainry/domainry-monitoring-sdk/modulehost"
	appdelivery "github.com/domainry/domainry-notification/internal/application/delivery"
	notificationmonitoring "github.com/domainry/domainry-notification/internal/monitoring"
	"github.com/domainry/domainry-notification/internal/monitoringmodel"
)

type notificationMonitoringRuntimeHost interface {
	NotificationMonitoringRuntime() *notificationmonitoring.RuntimeState
}

type monitoredDeliveryDispatcher struct {
	delegate appdelivery.Dispatcher
	runtime  *notificationmonitoring.RuntimeState
}

func (dispatcher monitoredDeliveryDispatcher) Dispatch(ctx context.Context, request appdelivery.DispatchRequest) (appdelivery.DispatchReceipt, error) {
	started := time.Now()
	receipt, err := dispatcher.delegate.Dispatch(ctx, request)
	dispatcher.runtime.RecordProviderCall(time.Since(started), err)
	return receipt, err
}

func (b *binding) MonitoringProvider() monitoringmodulehost.Provider {
	if b == nil {
		return nil
	}
	return b.monitoringProvider
}

func (b *binding) SetMonitoringProviderWorkerLaneRunning(lane string, running bool) {
	if b == nil || b.monitoringRuntime == nil {
		return
	}
	b.monitoringRuntime.SetWorkerLaneRunning(lane, running)
}

func (b *binding) MonitoringRuntimeSnapshot() monitoringmodel.RuntimeSnapshot {
	if b == nil || b.monitoringRuntime == nil {
		return monitoringmodel.RuntimeSnapshot{}
	}
	return b.monitoringRuntime.Snapshot(time.Now().UTC())
}

var _ appdelivery.Dispatcher = monitoredDeliveryDispatcher{}
