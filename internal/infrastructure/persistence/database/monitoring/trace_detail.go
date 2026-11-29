package monitoringstore

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"

	"github.com/domainry/domainry-foundation/secrets"
	"github.com/domainry/domainry-foundation/telemetry"
	monitoringcontract "github.com/domainry/domainry-monitoring-sdk/contract"
	delivery "github.com/domainry/domainry-notification/internal/domain/delivery/model"
	inbox "github.com/domainry/domainry-notification/internal/domain/inbox/model"
	"github.com/domainry/domainry-notification/internal/infrastructure/persistence/database/timejson"
	"github.com/domainry/domainry-notification/internal/monitoringmodel"
	"github.com/domainry/domainry-orm/query"
)

const (
	notificationTraceDetailOwner          = "notification"
	notificationTraceDetailSpanKind       = "notification"
	notificationInboxMaterializeOperation = "notification.inbox.materialize"
	notificationDeliveryDispatchOperation = "notification.delivery.dispatch"
)

type notificationTraceEvent struct {
	EventID, Source, Status, Raw, LastErrorCode string
	AttemptCount                                int
	OccurredAt, CreatedAt, UpdatedAt            int64
}

type notificationTraceDelivery struct {
	DeliveryID, EventID, Channel, Status, Raw, LastErrorCode, OutboxMessageID string
	AttemptCount                                                              int
	CreatedAt, UpdatedAt                                                      int64
}

// NotificationTraceDetail resolves only safe Tempo selectors against the
// authenticated workspace. Recipient identities, rendered copy, variables,
// leases, fencing state and the durable trace context never leave Notification.
func (source *Source) NotificationTraceDetail(ctx context.Context, request monitoringcontract.TraceDetailRequest, principal monitoringcontract.TraceDetailPrincipal) (monitoringcontract.TraceDetail, error) {
	if source == nil || source.database == nil || source.dialect == nil {
		return monitoringcontract.TraceDetail{}, notificationTraceDetailError(monitoringcontract.TraceDetailErrorUnavailable, nil)
	}
	if err := request.Validate(); err != nil || request.Owner != notificationTraceDetailOwner || request.SpanKind != notificationTraceDetailSpanKind || strings.TrimSpace(request.OwnerExecutionID) == "" || request.Attempt == nil || request.Step != nil {
		return monitoringcontract.TraceDetail{}, notificationTraceDetailError(monitoringcontract.TraceDetailErrorInvalid, err)
	}
	if err := principal.Validate(); err != nil {
		return monitoringcontract.TraceDetail{}, notificationTraceDetailError(monitoringcontract.TraceDetailErrorDenied, err)
	}
	if source.workspaceID != "" && source.workspaceID != principal.WorkspaceID {
		return monitoringcontract.TraceDetail{}, notificationTraceDetailError(monitoringcontract.TraceDetailErrorNotFound, nil)
	}
	switch request.OperationKey {
	case notificationInboxMaterializeOperation:
		return source.notificationEventTraceDetail(ctx, request, principal)
	case notificationDeliveryDispatchOperation:
		return source.notificationDeliveryTraceDetail(ctx, request, principal)
	default:
		return monitoringcontract.TraceDetail{}, notificationTraceDetailError(monitoringcontract.TraceDetailErrorInvalid, nil)
	}
}

func (source *Source) notificationEventTraceDetail(ctx context.Context, request monitoringcontract.TraceDetailRequest, principal monitoringcontract.TraceDetailPrincipal) (monitoringcontract.TraceDetail, error) {
	if request.ContentReference != monitoringmodel.ContentReference("event", request.OwnerExecutionID) {
		return monitoringcontract.TraceDetail{}, notificationTraceDetailError(monitoringcontract.TraceDetailErrorNotFound, nil)
	}
	statement, args, err := query.NewWorkspaceSelectBuilder(source.dialect, "_notification_events", principal.WorkspaceID).
		Columns("event_id", "source", "status", "payload_json", "attempt_count", "last_error_code", "occurred_at", "created_at", "updated_at").
		Where(query.Equal("event_id", request.OwnerExecutionID)).Limit(1).Build()
	if err != nil {
		return monitoringcontract.TraceDetail{}, notificationTraceDetailError(monitoringcontract.TraceDetailErrorUnavailable, err)
	}
	var row notificationTraceEvent
	err = source.database.QueryRowContext(ctx, statement, args...).Scan(&row.EventID, &row.Source, &row.Status, &row.Raw, &row.AttemptCount, &row.LastErrorCode, &row.OccurredAt, &row.CreatedAt, &row.UpdatedAt)
	if err == sql.ErrNoRows {
		return monitoringcontract.TraceDetail{}, notificationTraceDetailError(monitoringcontract.TraceDetailErrorNotFound, nil)
	}
	if err != nil {
		return monitoringcontract.TraceDetail{}, notificationTraceDetailError(monitoringcontract.TraceDetailErrorUnavailable, err)
	}
	if !notificationTraceAttemptExists(row.Status, row.AttemptCount, *request.Attempt) {
		return monitoringcontract.TraceDetail{}, notificationTraceDetailError(monitoringcontract.TraceDetailErrorNotFound, nil)
	}
	var event inbox.Event
	if err = timejson.Unmarshal([]byte(row.Raw), &event); err != nil {
		return monitoringcontract.TraceDetail{}, notificationTraceDetailError(monitoringcontract.TraceDetailErrorUnavailable, err)
	}
	definition, err := notificationTraceDetailSection("definition", "Notification event", map[string]any{
		"source": row.Source, "event_type": event.EventType, "category": event.Category, "severity": event.Severity,
		"recipient_count": len(event.RecipientUserIDs), "audience_resolver_count": len(event.AudienceResolverKeys), "channel_plan_count": len(event.ChannelPlans),
	})
	if err != nil {
		return monitoringcontract.TraceDetail{}, notificationTraceDetailError(monitoringcontract.TraceDetailErrorUnavailable, err)
	}
	state, err := notificationTraceDetailSection("state", "Current durable state", map[string]any{
		"status": row.Status, "requested_attempt": *request.Attempt, "failed_attempts": row.AttemptCount,
		"last_error_code": row.LastErrorCode, "occurred_at": notificationTraceTime(row.OccurredAt),
		"created_at": notificationTraceTime(row.CreatedAt), "updated_at": notificationTraceTime(row.UpdatedAt),
	})
	if err != nil {
		return monitoringcontract.TraceDetail{}, notificationTraceDetailError(monitoringcontract.TraceDetailErrorUnavailable, err)
	}
	return notificationTraceDetail(request, "Notification event materialization", definition, state), nil
}

func (source *Source) notificationDeliveryTraceDetail(ctx context.Context, request monitoringcontract.TraceDetailRequest, principal monitoringcontract.TraceDetailPrincipal) (monitoringcontract.TraceDetail, error) {
	if request.ContentReference != monitoringmodel.ContentReference("delivery", request.OwnerExecutionID) {
		return monitoringcontract.TraceDetail{}, notificationTraceDetailError(monitoringcontract.TraceDetailErrorNotFound, nil)
	}
	statement, args, err := query.NewWorkspaceSelectBuilder(source.dialect, "_notification_deliveries", principal.WorkspaceID).
		Columns("delivery_id", "event_id", "channel", "status", "payload_json", "attempt_count", "last_error_code", "outbox_message_id", "created_at", "updated_at").
		Where(query.Equal("delivery_id", request.OwnerExecutionID)).Limit(1).Build()
	if err != nil {
		return monitoringcontract.TraceDetail{}, notificationTraceDetailError(monitoringcontract.TraceDetailErrorUnavailable, err)
	}
	var row notificationTraceDelivery
	err = source.database.QueryRowContext(ctx, statement, args...).Scan(&row.DeliveryID, &row.EventID, &row.Channel, &row.Status, &row.Raw, &row.AttemptCount, &row.LastErrorCode, &row.OutboxMessageID, &row.CreatedAt, &row.UpdatedAt)
	if err == sql.ErrNoRows {
		return monitoringcontract.TraceDetail{}, notificationTraceDetailError(monitoringcontract.TraceDetailErrorNotFound, nil)
	}
	if err != nil {
		return monitoringcontract.TraceDetail{}, notificationTraceDetailError(monitoringcontract.TraceDetailErrorUnavailable, err)
	}
	if !notificationTraceAttemptExists(row.Status, row.AttemptCount, *request.Attempt) {
		return monitoringcontract.TraceDetail{}, notificationTraceDetailError(monitoringcontract.TraceDetailErrorNotFound, nil)
	}
	var plan delivery.Plan
	if err = timejson.Unmarshal([]byte(row.Raw), &plan); err != nil {
		return monitoringcontract.TraceDetail{}, notificationTraceDetailError(monitoringcontract.TraceDetailErrorUnavailable, err)
	}
	definition, err := notificationTraceDetailSection("definition", "Delivery plan", map[string]any{
		"event_id": row.EventID, "channel": row.Channel, "template_key": plan.TemplateKey,
		"connector_key": plan.ConnectorKey, "operation": plan.Operation, "delivery_mode": plan.DeliveryMode,
		"mandatory": plan.Mandatory, "recipient_count": len(plan.RecipientUserIDs),
	})
	if err != nil {
		return monitoringcontract.TraceDetail{}, notificationTraceDetailError(monitoringcontract.TraceDetailErrorUnavailable, err)
	}
	state, err := notificationTraceDetailSection("state", "Current durable state", map[string]any{
		"status": row.Status, "requested_attempt": *request.Attempt, "failed_attempts": row.AttemptCount,
		"last_error_code": row.LastErrorCode, "outbox_created": strings.TrimSpace(row.OutboxMessageID) != "",
		"created_at": notificationTraceTime(row.CreatedAt), "updated_at": notificationTraceTime(row.UpdatedAt),
	})
	if err != nil {
		return monitoringcontract.TraceDetail{}, notificationTraceDetailError(monitoringcontract.TraceDetailErrorUnavailable, err)
	}
	return notificationTraceDetail(request, "Notification delivery dispatch", definition, state), nil
}

func notificationTraceAttemptExists(status string, failedAttempts, requested int) bool {
	if requested < 1 {
		return false
	}
	maximum := failedAttempts
	switch strings.TrimSpace(status) {
	case "processing", "materialized", "planned", "cancelled":
		maximum++
	}
	return requested <= maximum
}

func notificationTraceDetail(request monitoringcontract.TraceDetailRequest, title string, sections ...monitoringcontract.TraceDetailSection) monitoringcontract.TraceDetail {
	return monitoringcontract.TraceDetail{
		ContractVersion: monitoringcontract.TraceDetailContractVersion,
		Owner:           request.Owner, OwnerExecutionID: request.OwnerExecutionID, ContentReference: request.ContentReference,
		SpanKind: request.SpanKind, Title: title, Sections: sections, Redacted: true, RetrievedAt: time.Now().UTC(),
	}
}

func notificationTraceTime(value int64) any {
	if value == 0 {
		return nil
	}
	return time.UnixMilli(value).UTC()
}

func notificationTraceDetailSection(key, label string, value any) (monitoringcontract.TraceDetailSection, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return monitoringcontract.TraceDetailSection{}, err
	}
	var decoded any
	if err = json.Unmarshal(raw, &decoded); err != nil {
		return monitoringcontract.TraceDetailSection{}, err
	}
	payload, err := json.Marshal(redactNotificationTraceValue(decoded))
	if err != nil {
		return monitoringcontract.TraceDetailSection{}, err
	}
	originalBytes, truncated := int64(len(payload)), false
	if len(payload) > monitoringcontract.TraceDetailMaxSectionBytes {
		digest := sha256.Sum256(payload)
		payload, err = json.Marshal(map[string]any{"truncated": true, "original_bytes": originalBytes, "content_sha256": hex.EncodeToString(digest[:])})
		if err != nil {
			return monitoringcontract.TraceDetailSection{}, err
		}
		truncated = true
	}
	digest := sha256.Sum256(payload)
	return monitoringcontract.TraceDetailSection{
		Key: key, Label: label, MediaType: monitoringcontract.TraceDetailMediaTypeJSON, Content: payload,
		PayloadSHA256: hex.EncodeToString(digest[:]), OriginalBytes: originalBytes, Truncated: truncated,
		RedactionLabels: []string{"credential", "recipient", "content", "variables", "runtime_trace_context", "lease", "fencing"},
	}, nil
}

func redactNotificationTraceValue(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(typed))
		for key, item := range typed {
			normalized := strings.ToLower(strings.TrimSpace(key))
			if secrets.IsSensitiveKey(key) || normalized == "recipient" || normalized == "recipient_user_ids" || normalized == "variables" || normalized == "snapshot" || normalized == "localized_snapshots" || normalized == "lease_owner" || normalized == "lease_expires_at" || normalized == "fencing_token" || normalized == "traceparent" || normalized == "tracestate" || normalized == "request_id" || normalized == "trace_context" || normalized == telemetry.AsyncPayloadKey {
				out[key] = secrets.Redacted
				continue
			}
			out[key] = redactNotificationTraceValue(item)
		}
		return out
	case []any:
		out := make([]any, len(typed))
		for index, item := range typed {
			out[index] = redactNotificationTraceValue(item)
		}
		return out
	case string:
		return secrets.RedactText(typed)
	default:
		return value
	}
}

func notificationTraceDetailError(code monitoringcontract.TraceDetailErrorCode, err error) error {
	return monitoringcontract.NewTraceDetailError(code, err)
}
