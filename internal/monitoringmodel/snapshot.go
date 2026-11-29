package monitoringmodel

import "time"

const ObservationWindow = 5 * time.Minute

type PersistenceSnapshot struct {
	ObservedAt          time.Time
	InboxQueued         int64
	InboxRetrying       int64
	InboxLive           int64
	InboxLocalLive      int64
	InboxExpired        int64
	InboxDeadLetters    int64
	DeliveryQueued      int64
	DeliveryRetrying    int64
	DeliveryLive        int64
	DeliveryLocalLive   int64
	DeliveryExpired     int64
	DeliveryDeadLetters int64
	OldestRecoveryAt    time.Time
	Arrivals            int64
	Completions         int64
	DeliveryTotal       int64
	DeliveryGood        int64
	DeliveryBad         int64
}

type ProviderSnapshot struct {
	Window       time.Duration
	Total        int64
	Failures     int64
	LatencyTotal time.Duration
}

type RuntimeSnapshot struct {
	WorkerRunning      bool
	WorkerSlots        int64
	ProviderConfigured bool
	Provider           ProviderSnapshot
}
