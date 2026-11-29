package inbox

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/domainry/domainry-foundation/requestcontext"
	"github.com/domainry/domainry-foundation/telemetry"
	notification "github.com/domainry/domainry-notification/internal/domain/notification/model"
	"github.com/domainry/domainry-notification/internal/monitoringmodel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

const inboxMaterializeOperation = "notification.inbox.materialize"

func startInboxMaterializeTrace(ctx context.Context, event Event, now time.Time) (context.Context, trace.Span) {
	link := notificationAsyncLink(event.TraceContext)
	if link.OwnerExecutionID == "" {
		link.OwnerExecutionID = event.EventID
	}
	ctx = requestcontext.WithOwnerExecutionID(ctx, event.EventID)
	wait := now.Sub(time.UnixMilli(notification.TimestampMillis(event.UpdatedAt)))
	if wait < 0 {
		wait = 0
	}
	return telemetry.StartAsyncSpan(ctx, "github.com/domainry/domainry-notification/inbox", inboxMaterializeOperation, link,
		trace.WithSpanKind(trace.SpanKindConsumer),
		trace.WithAttributes(
			attribute.String("domainry.owner", "notification"),
			attribute.String("domainry.module", "notification"),
			attribute.String("domainry.operation.key", inboxMaterializeOperation),
			attribute.String("domainry.operation.kind", "materialize"),
			attribute.String("domainry.span.kind", "notification"),
			attribute.String("domainry.execution_id", event.EventID),
			attribute.String("domainry.content.reference", monitoringmodel.ContentReference("event", event.EventID)),
			attribute.Int("domainry.attempt", event.AttemptCount+1),
			attribute.Float64("domainry.queue.wait_ms", float64(wait)/float64(time.Millisecond)),
		),
	)
}

func finishInboxMaterializeTrace(span trace.Span, err error) {
	if span == nil {
		return
	}
	outcome := "materialized"
	if err != nil {
		outcome = "error"
		code := notificationTraceErrorCode(err)
		span.SetStatus(codes.Error, code)
		span.SetAttributes(attribute.String("domainry.error.code", code), attribute.String("domainry.error.kind", "notification_materialization"))
	}
	span.SetAttributes(attribute.String("domainry.outcome", outcome))
	span.End()
}

func notificationAsyncLink(raw []byte) telemetry.AsyncLink {
	var payload map[string]any
	if len(raw) == 0 || json.Unmarshal(raw, &payload) != nil {
		return telemetry.AsyncLink{}
	}
	return telemetry.ParseAsyncLink(payload)
}

func notificationTraceErrorCode(err error) string {
	if err == nil {
		return ""
	}
	if code := strings.TrimSpace(notification.ErrorCode(err)); code != "" {
		return code
	}
	return "notification_processing_failed"
}
