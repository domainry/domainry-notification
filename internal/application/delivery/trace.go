package delivery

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

const deliveryDispatchOperation = "notification.delivery.dispatch"

func startDeliveryDispatchTrace(ctx context.Context, plan Plan, now time.Time, links ...trace.Link) (context.Context, trace.Span) {
	link := deliveryAsyncLink(plan.TraceContext)
	if link.OwnerExecutionID == "" {
		link.OwnerExecutionID = plan.DeliveryID
	}
	ctx = requestcontext.WithOwnerExecutionID(ctx, plan.DeliveryID)
	wait := now.Sub(time.UnixMilli(notification.TimestampMillis(plan.UpdatedAt)))
	if wait < 0 {
		wait = 0
	}
	options := []trace.SpanStartOption{
		trace.WithSpanKind(trace.SpanKindConsumer),
		trace.WithAttributes(
			attribute.String("domainry.owner", "notification"),
			attribute.String("domainry.module", "notification"),
			attribute.String("domainry.operation.key", deliveryDispatchOperation),
			attribute.String("domainry.operation.kind", "dispatch"),
			attribute.String("domainry.span.kind", "notification"),
			attribute.String("domainry.execution_id", plan.DeliveryID),
			attribute.String("domainry.content.reference", monitoringmodel.ContentReference("delivery", plan.DeliveryID)),
			attribute.Int("domainry.attempt", plan.AttemptCount+1),
			attribute.Float64("domainry.queue.wait_ms", float64(wait)/float64(time.Millisecond)),
		),
	}
	if len(links) > 0 {
		options = append(options, trace.WithLinks(links...))
	}
	return telemetry.StartAsyncSpan(ctx, "github.com/domainry/domainry-notification/delivery", deliveryDispatchOperation, link, options...)
}

func finishDeliveryDispatchTrace(span trace.Span, outcome string, err error) {
	if span == nil {
		return
	}
	outcome = strings.TrimSpace(outcome)
	if outcome == "" {
		outcome = "planned"
	}
	if err != nil {
		outcome = "error"
		code := deliveryTraceErrorCode(err)
		span.SetStatus(codes.Error, code)
		span.SetAttributes(attribute.String("domainry.error.code", code), attribute.String("domainry.error.kind", "notification_delivery"))
	}
	span.SetAttributes(attribute.String("domainry.outcome", outcome))
	span.End()
}

func deliveryAsyncLink(raw []byte) telemetry.AsyncLink {
	var payload map[string]any
	if len(raw) == 0 || json.Unmarshal(raw, &payload) != nil {
		return telemetry.AsyncLink{}
	}
	return telemetry.ParseAsyncLink(payload)
}

func deliverySpanLink(raw []byte) (trace.Link, bool) {
	link := deliveryAsyncLink(raw)
	traceID, traceErr := trace.TraceIDFromHex(link.TraceID)
	spanID, spanErr := trace.SpanIDFromHex(link.SpanID)
	if traceErr != nil || spanErr != nil || !traceID.IsValid() || !spanID.IsValid() {
		return trace.Link{}, false
	}
	return trace.Link{SpanContext: trace.NewSpanContext(trace.SpanContextConfig{
		TraceID: traceID, SpanID: spanID, TraceFlags: trace.TraceFlags(link.TraceFlags), Remote: true,
	})}, true
}

func deliveryTraceErrorCode(err error) string {
	if err == nil {
		return ""
	}
	if code := strings.TrimSpace(notification.ErrorCode(err)); code != "" {
		return code
	}
	return "notification_delivery_failed"
}
