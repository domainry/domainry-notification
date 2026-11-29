package monitoringstore

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/domainry/domainry-notification-sdk/modulehost"
	"github.com/domainry/domainry-notification/internal/monitoringmodel"
	"github.com/domainry/domainry-orm/query"
	"github.com/domainry/domainry-orm/sqlhost"
)

type Source struct {
	database     sqlhost.Database
	dialect      modulehost.Dialect
	workspaceID  string
	workerID     string
	workerPrefix bool
}

func New(database sqlhost.Database, dialect modulehost.Dialect, workspaceID, workerID string, workerPrefix bool) (*Source, error) {
	if database == nil || dialect == nil || strings.TrimSpace(workerID) == "" {
		return nil, fmt.Errorf("Notification monitoring database, dialect, and worker identity are required")
	}
	return &Source{database: database, dialect: dialect, workspaceID: strings.TrimSpace(workspaceID), workerID: strings.TrimSpace(workerID), workerPrefix: workerPrefix}, nil
}

type tableSnapshot struct {
	queued, retrying, live, localLive, expired, dead int64
	arrivals, completions, good, bad                 int64
	oldest                                           time.Time
}

func (source *Source) NotificationMonitoringSnapshot(ctx context.Context, now time.Time) (monitoringmodel.PersistenceSnapshot, error) {
	now = now.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}
	events, err := source.tableSnapshot(ctx, "_notification_events", now, query.Equal("status", "materialized"), query.In("status", "materialized", "failed"), nil)
	if err != nil {
		return monitoringmodel.PersistenceSnapshot{}, err
	}
	deliveries, err := source.tableSnapshot(ctx, "_notification_deliveries", now, query.Equal("status", "planned"), query.In("status", "planned", "cancelled", "failed"), query.Equal("status", "failed"))
	if err != nil {
		return monitoringmodel.PersistenceSnapshot{}, err
	}
	oldest := events.oldest
	if oldest.IsZero() || !deliveries.oldest.IsZero() && deliveries.oldest.Before(oldest) {
		oldest = deliveries.oldest
	}
	return monitoringmodel.PersistenceSnapshot{
		ObservedAt:  now,
		InboxQueued: events.queued, InboxRetrying: events.retrying, InboxLive: events.live, InboxLocalLive: events.localLive, InboxExpired: events.expired, InboxDeadLetters: events.dead,
		DeliveryQueued: deliveries.queued, DeliveryRetrying: deliveries.retrying, DeliveryLive: deliveries.live, DeliveryLocalLive: deliveries.localLive, DeliveryExpired: deliveries.expired, DeliveryDeadLetters: deliveries.dead,
		OldestRecoveryAt: oldest, Arrivals: events.arrivals + deliveries.arrivals, Completions: events.completions + deliveries.completions,
		DeliveryTotal: deliveries.good + deliveries.bad, DeliveryGood: deliveries.good, DeliveryBad: deliveries.bad,
	}, nil
}

func (source *Source) tableSnapshot(ctx context.Context, table string, now time.Time, good, terminal, bad query.Predicate) (tableSnapshot, error) {
	nowMillis := now.UnixMilli()
	windowStart := now.Add(-monitoringmodel.ObservationWindow).UnixMilli()
	queued := query.Equal("status", "queued")
	retrying := query.And(queued, query.GreaterThan("attempt_count", 0))
	live := query.And(query.Equal("status", "processing"), query.GreaterThan("lease_expires_at", nowMillis))
	expired := query.And(query.Equal("status", "processing"), query.LessThanOrEqual("lease_expires_at", nowMillis))
	dead := query.Equal("status", "failed")
	localOwner := query.Equal("lease_owner", source.workerID)
	if source.workerPrefix {
		localOwner = query.Or(localOwner, query.Like("lease_owner", source.workerID+":%"))
	}
	localLive := query.And(live, localOwner)
	actionable := query.Or(queued, expired, dead)
	arrived := query.GreaterThanOrEqual("created_at", windowStart)
	completed := query.And(terminal, query.GreaterThanOrEqual("updated_at", windowStart))
	good = query.And(good, query.GreaterThanOrEqual("updated_at", windowStart))
	if bad == nil {
		bad = query.And(dead, query.GreaterThanOrEqual("updated_at", windowStart))
	} else {
		bad = query.And(bad, query.GreaterThanOrEqual("updated_at", windowStart))
	}
	one, zero := int64(1), int64(0)
	count := func(predicate query.Predicate) query.Expression {
		return query.Coalesce(query.Sum(query.CaseWhen(predicate, one).Else(zero)), query.Value(zero))
	}
	base := query.Predicate(nil)
	if source.workspaceID != "" {
		base = query.Equal("workspace_id", source.workspaceID)
	}
	builder := query.NewSelectBuilder(source.dialect, table).Projections(
		query.Project(count(queued)), query.Project(count(retrying)), query.Project(count(live)), query.Project(count(localLive)),
		query.Project(count(expired)), query.Project(count(dead)), query.Project(count(arrived)), query.Project(count(completed)),
		query.Project(count(good)), query.Project(count(bad)), query.Project(query.Min(query.CaseWhen(actionable, query.Column("created_at")))),
	)
	if base != nil {
		builder.Where(base)
	}
	statement, args, err := builder.Build()
	if err != nil {
		return tableSnapshot{}, err
	}
	var out tableSnapshot
	var oldest sql.NullInt64
	if err = source.database.QueryRowContext(ctx, statement, args...).Scan(
		&out.queued, &out.retrying, &out.live, &out.localLive, &out.expired, &out.dead,
		&out.arrivals, &out.completions, &out.good, &out.bad, &oldest,
	); err != nil {
		return tableSnapshot{}, fmt.Errorf("aggregate Notification monitoring table %s: %w", table, err)
	}
	if oldest.Valid {
		out.oldest = time.UnixMilli(oldest.Int64).UTC()
	}
	return out, nil
}
