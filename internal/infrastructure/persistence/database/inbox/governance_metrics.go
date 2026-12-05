package inboxstore

import (
	"context"
	"fmt"
	"strings"

	"github.com/domainry/domainry-notification/internal/domain/inbox/service"
	notification "github.com/domainry/domainry-notification/internal/domain/notification/model"
	"github.com/domainry/domainry-orm/query"
)

var _ inbox.MetricsStore = (*Store)(nil)

func (s *Store) GovernanceMetrics(ctx context.Context, tenantID notification.TenantID, since string) (inbox.GovernanceMetrics, error) {
	since = strings.TrimSpace(since)
	if tenantID == "" || since == "" {
		return inbox.GovernanceMetrics{}, fmt.Errorf("notification governance metrics tenant and lower bound are required")
	}
	ctx = s.tenantScope.Context(ctx, tenantID)
	result := inbox.GovernanceMetrics{Since: since, GeneratedAt: notification.Timestamp(s.clock.Now())}
	predicate := query.And(query.Equal("tenant_id", tenantID.String()), query.GreaterThanOrEqual("last_occurred_at", notification.TimestampMillis(since)))
	var err error
	if result.Summary, err = s.inboxAggregateSummary(ctx, tenantID.String(), predicate); err != nil {
		return result, err
	}
	result.Summary.Key = "all"
	dimensions := []struct {
		column string
		value  *[]inbox.Aggregate
	}{{"event_type", &result.ByEventType}, {"category", &result.ByCategory}, {"severity", &result.BySeverity}, {"source", &result.BySource}}
	for _, dimension := range dimensions {
		*dimension.value, err = s.inboxAggregateRows(ctx, tenantID.String(), predicate, dimension.column)
		if err != nil {
			return result, err
		}
	}
	if result.Failures, err = s.eventFailureMetrics(ctx, tenantID, since); err != nil {
		return result, err
	}
	return result, nil
}

func (s *Store) eventFailureMetrics(ctx context.Context, tenantID notification.TenantID, since string) (inbox.FailureMetrics, error) {
	result := inbox.FailureMetrics{}
	predicate := query.And(query.Equal("tenant_id", tenantID.String()), query.GreaterThanOrEqual("occurred_at", notification.TimestampMillis(since)))
	projections := []query.Projection{
		query.Project(query.CountAll()),
		query.Project(query.Coalesce(query.Sum(query.CaseWhen(query.Equal("disposition", "retry_scheduled"), 1).Else(0)), query.Value(0))),
		query.Project(query.Coalesce(query.Sum(query.CaseWhen(query.Equal("disposition", "dead_letter"), 1).Else(0)), query.Value(0))),
	}
	statement, args, err := query.NewTenantSelectBuilder(s.Renderer, "_notification_delivery_attempts", tenantID.String()).Projections(projections...).Where(predicate).Build()
	if err != nil {
		return result, err
	}
	if err := s.Database.QueryRowContext(ctx, statement, args...).Scan(&result.Total, &result.RetryScheduled, &result.DeadLetter); err != nil {
		return result, fmt.Errorf("aggregate notification delivery attempts: %w", err)
	}
	dimensions := []struct {
		column string
		value  *[]inbox.FailureAggregate
	}{{"stage", &result.ByStage}, {"error_code", &result.ByErrorCode}}
	for _, dimension := range dimensions {
		statement, args, err := query.NewTenantSelectBuilder(s.Renderer, "_notification_delivery_attempts", tenantID.String()).Projections(query.Project(query.Column(dimension.column)), query.Project(query.CountAll())).Where(predicate).GroupBy(query.Column(dimension.column)).OrderBy(query.DescendingExpression(query.CountAll()), query.Ascending(dimension.column)).Build()
		if err != nil {
			return result, err
		}
		rows, err := s.Database.QueryContext(ctx, statement, args...)
		if err != nil {
			return result, fmt.Errorf("aggregate notification delivery attempts by %s: %w", dimension.column, err)
		}
		values := []inbox.FailureAggregate{}
		for rows.Next() {
			var value inbox.FailureAggregate
			if err := rows.Scan(&value.Key, &value.Count); err != nil {
				_ = rows.Close()
				return result, err
			}
			values = append(values, value)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return result, err
		}
		_ = rows.Close()
		*dimension.value = values
	}
	return result, nil
}

func inboxAggregateProjections() []query.Projection {
	return []query.Projection{
		query.Project(query.CountAll()),
		query.Project(query.Coalesce(query.Sum(query.Column("occurrence_count")), query.Value(0))),
		query.Project(query.Coalesce(query.Sum(query.CaseWhen(query.Equal("read_at", int64(0)), 1).Else(0)), query.Value(0))),
		query.Project(query.Coalesce(query.Sum(query.CaseWhen(query.Equal("action_state", "open"), 1).Else(0)), query.Value(0))),
		query.Project(query.Coalesce(query.Sum(query.CaseWhen(query.Equal("alert_state", "firing"), 1).Else(0)), query.Value(0))),
	}
}

func (s *Store) inboxAggregateSummary(ctx context.Context, tenantID string, predicate query.Predicate) (inbox.Aggregate, error) {
	value := inbox.Aggregate{}
	statement, args, err := query.NewTenantSelectBuilder(s.Renderer, "_notification_inbox_items", tenantID).Projections(inboxAggregateProjections()...).Where(predicate).Build()
	if err != nil {
		return value, err
	}
	err = s.Database.QueryRowContext(ctx, statement, args...).
		Scan(&value.Items, &value.Occurrences, &value.Unread, &value.ActionRequired, &value.ActiveAlerts)
	if err != nil {
		return value, fmt.Errorf("aggregate notification inbox metrics: %w", err)
	}
	return value, nil
}

func (s *Store) inboxAggregateRows(ctx context.Context, tenantID string, predicate query.Predicate, column string) ([]inbox.Aggregate, error) {
	projections := append([]query.Projection{query.Project(query.Column(column))}, inboxAggregateProjections()...)
	statement, args, err := query.NewTenantSelectBuilder(s.Renderer, "_notification_inbox_items", tenantID).Projections(projections...).Where(predicate).GroupBy(query.Column(column)).OrderBy(query.DescendingExpression(query.CountAll()), query.Ascending(column)).Build()
	if err != nil {
		return nil, err
	}
	rows, err := s.Database.QueryContext(ctx, statement, args...)
	if err != nil {
		return nil, fmt.Errorf("aggregate notification inbox metrics by %s: %w", column, err)
	}
	defer rows.Close()
	values := []inbox.Aggregate{}
	for rows.Next() {
		var value inbox.Aggregate
		if err := rows.Scan(&value.Key, &value.Items, &value.Occurrences, &value.Unread, &value.ActionRequired, &value.ActiveAlerts); err != nil {
			return nil, err
		}
		values = append(values, value)
	}
	return values, rows.Err()
}
