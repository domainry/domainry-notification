package deliverystore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/domainry/domainry-foundation/mutation"
	"github.com/domainry/domainry-notification/internal/domain/delivery/service"
	notification "github.com/domainry/domainry-notification/internal/domain/notification/model"
	"github.com/domainry/domainry-notification/internal/infrastructure/persistence/database/timejson"
	"github.com/domainry/domainry-orm/query"
	"github.com/domainry/domainry-orm/sqlhost"
)

var _ delivery.PlanStore = (*Store)(nil)

func (s *Store) GetPlan(ctx context.Context, tenantID notification.TenantID, planID string) (delivery.Plan, bool, error) {
	if tenantID == "" || strings.TrimSpace(planID) == "" {
		return delivery.Plan{}, false, fmt.Errorf("notification channel plan identity is required")
	}
	return s.planByID(s.tenantScope.Context(ctx, tenantID), tenantID, strings.TrimSpace(planID))
}

func (s *Store) ListDuePlans(ctx context.Context, now string, limit int) ([]delivery.Plan, error) {
	if limit <= 0 || limit > 100 {
		limit = 25
	}
	tenants, err := s.queueScopes.Tenants(ctx, s.Database, notification.WorkChannelPlan, tenantScanLimit(limit))
	if err != nil {
		return nil, err
	}
	plans := []delivery.Plan{}
	for _, tenantID := range tenants {
		values, listErr := s.listDuePlansForTenant(s.tenantScope.Context(ctx, tenantID), tenantID, strings.TrimSpace(now), limit)
		if listErr != nil {
			return nil, listErr
		}
		plans = append(plans, values...)
	}
	sort.SliceStable(plans, func(i, j int) bool {
		if plans[i].CreatedAt == plans[j].CreatedAt {
			return plans[i].ID < plans[j].ID
		}
		return plans[i].CreatedAt < plans[j].CreatedAt
	})
	if len(plans) > limit {
		plans = plans[:limit]
	}
	return plans, nil
}

func (s *Store) listDuePlansForTenant(ctx context.Context, tenantID notification.TenantID, now string, limit int) ([]delivery.Plan, error) {
	nowMillis := notification.TimestampMillis(now)
	due := query.Or(
		query.And(query.Equal("status", "queued"), query.Or(query.Equal("next_attempt_at", int64(0)), query.LessThanOrEqual("next_attempt_at", nowMillis))),
		query.And(query.Equal("status", "processing"), query.LessThanOrEqual("lease_expires_at", nowMillis)),
	)
	queryValue, args, err := query.NewTenantSelectBuilder(s.Renderer, notificationDeliveriesTable, tenantID.String()).Columns(channelPlanColumns...).Where(due).OrderBy(query.Ascending("id")).Limit(limit).Build()
	if err != nil {
		return nil, err
	}
	rows, err := s.Database.QueryContext(ctx, queryValue, args...)
	if err != nil {
		return nil, fmt.Errorf("list due notification channel plans: %w", err)
	}
	defer rows.Close()
	plans := []delivery.Plan{}
	for rows.Next() {
		plan, scanErr := scanPlan(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		plans = append(plans, plan)
	}
	return plans, rows.Err()
}

func (s *Store) ClaimPlan(ctx context.Context, tenantID notification.TenantID, planID, owner, now, expiresAt string) (delivery.Plan, bool, error) {
	planID, owner, now, expiresAt = strings.TrimSpace(planID), strings.TrimSpace(owner), strings.TrimSpace(now), strings.TrimSpace(expiresAt)
	if tenantID == "" || planID == "" || owner == "" || now == "" || expiresAt == "" {
		return delivery.Plan{}, false, fmt.Errorf("notification channel plan claim identity and lease are required")
	}
	ctx = s.tenantScope.Context(ctx, tenantID)
	nowMillis, expiresAtMillis := notification.TimestampMillis(now), notification.TimestampMillis(expiresAt)
	due := query.Or(query.And(query.Equal("status", "queued"), query.Or(query.Equal("next_attempt_at", int64(0)), query.LessThanOrEqual("next_attempt_at", nowMillis))), query.And(query.Equal("status", "processing"), query.LessThanOrEqual("lease_expires_at", nowMillis)))
	queryValue, args, err := query.NewTenantUpdateBuilder(s.Renderer, notificationDeliveriesTable, tenantID.String()).Set("status", "processing").Set("lease_owner", owner).Set("lease_expires_at", expiresAtMillis).SetExpression("fencing_token", query.Add(query.Column("fencing_token"), query.Value(1))).Set("updated_at", nowMillis).Where(query.And(query.Equal("delivery_id", planID), due)).Build()
	if err != nil {
		return delivery.Plan{}, false, err
	}
	result, err := s.Database.ExecContext(ctx, queryValue, args...)
	if err != nil {
		return delivery.Plan{}, false, fmt.Errorf("claim notification channel plan: %w", err)
	}
	count, err := result.RowsAffected()
	if err != nil || count != 1 {
		return delivery.Plan{}, false, err
	}
	return s.planByID(ctx, tenantID, planID)
}

func (s *Store) IsActionTerminal(ctx context.Context, plan delivery.Plan) (bool, error) {
	ctx = s.tenantScope.Context(ctx, plan.TenantID)
	queryValue, args, err := query.NewTenantSelectBuilder(s.Renderer, "_notification_inbox_items", plan.TenantID.String()).Projections(query.Project(query.CountAll()), query.Project(query.Coalesce(query.Sum(query.CaseWhen(query.Or(query.Equal("action_state", "open"), query.Equal("alert_state", "firing")), 1).Else(0)), query.Value(0)))).Where(query.Equal("event_id", plan.EventID)).Build()
	if err != nil {
		return false, err
	}
	var total, active int
	if err := s.Database.QueryRowContext(ctx, queryValue, args...).Scan(&total, &active); err != nil {
		return false, fmt.Errorf("inspect notification channel plan action state: %w", err)
	}
	return total > 0 && active == 0, nil
}

func (s *Store) CancelPlan(ctx context.Context, plan delivery.Plan, reasonCode, updatedAt string) error {
	return s.transitionPlan(ctx, plan, "cancelled", 0, reasonCode, "", "", updatedAt)
}

func (s *Store) CompletePlan(ctx context.Context, plan delivery.Plan, outboxMessageID, updatedAt string) error {
	return s.transitionPlan(ctx, plan, "planned", 0, "", outboxMessageID, "", updatedAt)
}

func (s *Store) RetryPlan(ctx context.Context, plan delivery.Plan, errorCode, nextAttemptAt, updatedAt string) error {
	return s.transitionPlanFailure(ctx, plan, "queued", errorCode, nextAttemptAt, updatedAt, "retry_scheduled", 1)
}

func (s *Store) FailPlan(ctx context.Context, plan delivery.Plan, errorCode, updatedAt string) error {
	return s.transitionPlanFailure(ctx, plan, "failed", errorCode, "", updatedAt, "dead_letter", 0)
}

func (s *Store) CompletePlanBatch(ctx context.Context, plans []delivery.Plan, outboxMessageID, updatedAt string) error {
	if len(plans) == 0 {
		return nil
	}
	tenantID := plans[0].TenantID
	for _, plan := range plans {
		if tenantID == "" || plan.TenantID != tenantID {
			return fmt.Errorf("notification channel plan batch must belong to one tenant")
		}
	}
	ctx = s.tenantScope.Context(ctx, tenantID)
	tx, err := s.Database.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, plan := range plans {
		if err := s.transitionPlanWith(ctx, tx, plan, "planned", 0, "", outboxMessageID, "", updatedAt); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) transitionPlan(ctx context.Context, plan delivery.Plan, status string, attemptIncrement int, errorCode, outboxMessageID, nextAttemptAt, updatedAt string) error {
	return s.transitionPlanWith(s.tenantScope.Context(ctx, plan.TenantID), s.Database, plan, status, attemptIncrement, errorCode, outboxMessageID, nextAttemptAt, updatedAt)
}

func (s *Store) transitionPlanFailure(ctx context.Context, plan delivery.Plan, status, errorCode, nextAttemptAt, updatedAt, disposition string, retryable int) error {
	ctx = s.tenantScope.Context(ctx, plan.TenantID)
	tx, err := s.Database.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := s.transitionPlanWith(ctx, tx, plan, status, 1, errorCode, "", nextAttemptAt, updatedAt); err != nil {
		return err
	}
	columns := []string{"tenant_id", "attempt_kind", "event_id", "delivery_id", "event_type", "source", "source_event_id", "channel", "stage", "error_code", "attempt", "disposition", "retryable", "next_attempt_at", "fencing_token", "occurred_at"}
	_, err = s.TenantInsert(ctx, tx, plan.TenantID.String(), "_notification_delivery_attempts", columns,
		plan.TenantID.String(), "channel", plan.EventID, plan.DeliveryID, "", "", "", plan.Channel, "channel_dispatch",
		strings.TrimSpace(errorCode), plan.AttemptCount+1, disposition, retryable, notification.TimestampMillis(nextAttemptAt), plan.FencingToken, notification.TimestampMillis(updatedAt))
	if err != nil {
		return fmt.Errorf("record notification channel delivery attempt: %w", err)
	}
	return tx.Commit()
}

func (s *Store) transitionPlanWith(ctx context.Context, executor sqlhost.Executor, plan delivery.Plan, status string, attemptIncrement int, errorCode, outboxMessageID, nextAttemptAt, updatedAt string) error {
	errorCode, outboxMessageID, nextAttemptAt, updatedAt = strings.TrimSpace(errorCode), strings.TrimSpace(outboxMessageID), strings.TrimSpace(nextAttemptAt), strings.TrimSpace(updatedAt)
	if errorCode != "" && !failureCodePattern.MatchString(errorCode) {
		return fmt.Errorf("notification channel plan error code is invalid")
	}
	queryValue, args, err := query.NewTenantUpdateBuilder(s.Renderer, notificationDeliveriesTable, plan.TenantID.String()).Set("status", status).SetExpression("attempt_count", query.Add(query.Column("attempt_count"), query.Value(attemptIncrement))).Set("next_attempt_at", notification.TimestampMillis(nextAttemptAt)).Set("last_error_code", errorCode).Set("outbox_message_id", outboxMessageID).Set("lease_owner", "").Set("lease_expires_at", int64(0)).Set("updated_at", notification.TimestampMillis(updatedAt)).Where(query.And(query.Equal("delivery_id", plan.DeliveryID), query.Equal("status", "processing"), query.Equal("lease_owner", plan.LeaseOwner), query.Equal("fencing_token", plan.FencingToken))).Build()
	if err != nil {
		return err
	}
	result, err := executor.ExecContext(ctx, queryValue, args...)
	if err != nil {
		return fmt.Errorf("transition notification channel plan: %w", err)
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return mutation.MutationConflict("notification_channel_plan", plan.DeliveryID, mutation.MutationConflictLeaseLost, nil)
	}
	return nil
}

func (s *Store) planByID(ctx context.Context, tenantID notification.TenantID, planID string) (delivery.Plan, bool, error) {
	queryValue, args, err := query.NewTenantSelectBuilder(s.Renderer, notificationDeliveriesTable, tenantID.String()).Columns(channelPlanColumns...).Where(query.Equal("delivery_id", planID)).Build()
	if err != nil {
		return delivery.Plan{}, false, err
	}
	plan, err := scanPlan(s.Database.QueryRowContext(ctx, queryValue, args...))
	if errors.Is(err, sql.ErrNoRows) {
		return delivery.Plan{}, false, nil
	}
	return plan, err == nil, err
}

func scanPlan(row scanner) (delivery.Plan, error) {
	var plan delivery.Plan
	var physicalID int64
	var deliveryID, tenantID, eventID, channel, status, raw, traceContext, lastErrorCode, outboxMessageID, leaseOwner string
	var nextAttemptAt, leaseExpiresAt, createdAt, updatedAt int64
	var attemptCount int
	var fencingToken int64
	if err := row.Scan(&physicalID, &deliveryID, &tenantID, &eventID, &channel, &status, &raw, &traceContext, &attemptCount, &nextAttemptAt, &lastErrorCode, &outboxMessageID, &leaseOwner, &leaseExpiresAt, &fencingToken, &createdAt, &updatedAt); err != nil {
		return plan, err
	}
	if err := timejson.Unmarshal([]byte(raw), &plan); err != nil {
		return plan, fmt.Errorf("decode notification channel plan: %w", err)
	}
	plan.ID, plan.DeliveryID, plan.TenantID, plan.EventID, plan.Channel, plan.Status = physicalID, deliveryID, notification.TenantID(tenantID), eventID, channel, status
	plan.TraceContext = append([]byte(nil), traceContext...)
	plan.AttemptCount, plan.NextAttemptAt, plan.LastErrorCode, plan.OutboxMessageID = attemptCount, notification.MillisTimestamp(nextAttemptAt), lastErrorCode, outboxMessageID
	plan.LeaseOwner, plan.LeaseExpiresAt, plan.FencingToken = leaseOwner, notification.MillisTimestamp(leaseExpiresAt), fencingToken
	plan.CreatedAt, plan.UpdatedAt = notification.MillisTimestamp(createdAt), notification.MillisTimestamp(updatedAt)
	return plan, nil
}
