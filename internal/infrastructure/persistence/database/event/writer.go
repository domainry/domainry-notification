package eventstore

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/domainry/domainry-foundation/requestcontext"
	"github.com/domainry/domainry-foundation/telemetry"
	"github.com/domainry/domainry-notification/internal/domain/inbox/service"
	notification "github.com/domainry/domainry-notification/internal/domain/notification/model"
	"github.com/domainry/domainry-notification/internal/infrastructure/persistence/database/timejson"
	"github.com/domainry/domainry-orm/sqlhost"
)

var eventColumns = []string{
	"event_id", "workspace_id", "source", "source_event_id", "status", "payload_json", "trace_context", "attempt_count",
	"next_attempt_at", "last_error_code", "lease_owner", "lease_expires_at", "fencing_token",
	"occurred_at", "created_at", "updated_at",
}

var eventReadColumns = append([]string{"id"}, eventColumns...)

// InsertEvent writes a compiled event through the caller's executor. Passing a
// transaction preserves atomicity with Workflow, Record, Report, Automation,
// or Integration state. Commit, rollback, and after-commit wakeup remain owned
// by that caller.
func (s *Store) InsertEvent(ctx context.Context, executor sqlhost.Executor, event inbox.Event) error {
	if executor == nil {
		return fmt.Errorf("notification event executor is required")
	}
	if event.WorkspaceID == "" || event.EventID == "" {
		return fmt.Errorf("notification event identity is required")
	}
	if err := s.queueScopes.Register(ctx, executor, notification.WorkInboxEvent, event.WorkspaceID, event.UpdatedAt); err != nil {
		return fmt.Errorf("register notification inbox queue scope: %w", err)
	}
	raw, err := timejson.Marshal(event)
	if err != nil {
		return fmt.Errorf("encode notification event: %w", err)
	}
	traceContext, err := durableTraceContext(ctx, event.EventID)
	if err != nil {
		return err
	}
	event.TraceContext = traceContext
	ctx = s.workspaceScope.Context(ctx, event.WorkspaceID)
	_, err = s.WorkspaceInsert(ctx, executor, event.WorkspaceID.String(), "_notification_events", eventColumns, eventValues(event, string(raw))...)
	if err != nil {
		return fmt.Errorf("insert notification event: %w", err)
	}
	return nil
}

func eventValues(event inbox.Event, raw string) []any {
	return []any{
		event.EventID, event.WorkspaceID.String(), event.Source, event.SourceEventID, string(event.Status), raw, string(event.TraceContext), event.AttemptCount,
		notification.TimestampMillis(event.NextAttemptAt), event.LastErrorCode, event.LeaseOwner, notification.TimestampMillis(event.LeaseExpiresAt), event.FencingToken,
		notification.TimestampMillis(event.OccurredAt), notification.TimestampMillis(event.CreatedAt), notification.TimestampMillis(event.UpdatedAt),
	}
}

func durableTraceContext(ctx context.Context, executionID string) ([]byte, error) {
	ctx = requestcontext.WithOwnerExecutionID(ctx, strings.TrimSpace(executionID))
	encoded, err := json.Marshal(telemetry.CaptureAsyncLink(ctx))
	if err != nil {
		return nil, fmt.Errorf("encode Notification durable trace context: %w", err)
	}
	return encoded, nil
}
