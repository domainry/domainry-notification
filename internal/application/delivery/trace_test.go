package delivery

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/domainry/domainry-foundation/requestcontext"
	"github.com/domainry/domainry-foundation/telemetry"
	"github.com/domainry/domainry-notification/internal/monitoringmodel"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

func TestDeliveryDispatchTraceContinuesMaterializationAndLinksDigestInputs(t *testing.T) {
	recorder := deliveryTraceRecorder(t)
	firstTrace, _ := trace.TraceIDFromHex("4bf92f3577b34da6a3ce929d0e0e4736")
	firstSpan, _ := trace.SpanIDFromHex("00f067aa0ba902b7")
	secondTrace, _ := trace.TraceIDFromHex("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	secondSpan, _ := trace.SpanIDFromHex("bbbbbbbbbbbbbbbb")
	first := durableDeliveryTrace(t, firstTrace, firstSpan, "delivery-1")
	second := durableDeliveryTrace(t, secondTrace, secondSpan, "delivery-2")
	linked, valid := deliverySpanLink(second)
	if !valid {
		t.Fatal("second durable trace link is invalid")
	}
	plan := Plan{DeliveryID: "delivery-1", TraceContext: first, AttemptCount: 1, UpdatedAt: time.Now().UTC().Add(-time.Second).Format(time.RFC3339Nano)}
	_, span := startDeliveryDispatchTrace(t.Context(), plan, time.Now().UTC(), linked)
	finishDeliveryDispatchTrace(span, "planned", nil)

	ended := recorder.Ended()
	if len(ended) != 1 {
		t.Fatalf("ended spans=%d", len(ended))
	}
	observed := ended[0]
	if observed.Name() != deliveryDispatchOperation || observed.SpanKind() != trace.SpanKindConsumer || observed.Parent().TraceID() != firstTrace || observed.Parent().SpanID() != firstSpan {
		t.Fatalf("span name=%q kind=%v parent=%v", observed.Name(), observed.SpanKind(), observed.Parent())
	}
	if len(observed.Links()) != 1 || observed.Links()[0].SpanContext.TraceID() != secondTrace || observed.Links()[0].SpanContext.SpanID() != secondSpan {
		t.Fatalf("digest links=%+v", observed.Links())
	}
	attributes := deliveryTraceAttributes(observed.Attributes())
	if attributes["domainry.execution_id"] != "delivery-1" || attributes["domainry.content.reference"] != monitoringmodel.ContentReference("delivery", "delivery-1") || attributes["domainry.attempt"] != int64(2) || attributes["domainry.outcome"] != "planned" {
		t.Fatalf("attributes=%v", attributes)
	}
}

func durableDeliveryTrace(t *testing.T, traceID trace.TraceID, spanID trace.SpanID, executionID string) []byte {
	t.Helper()
	ctx := trace.ContextWithSpanContext(t.Context(), trace.NewSpanContext(trace.SpanContextConfig{TraceID: traceID, SpanID: spanID, TraceFlags: trace.FlagsSampled}))
	ctx = requestcontext.WithOwnerExecutionID(ctx, executionID)
	raw, err := json.Marshal(telemetry.CaptureAsyncLink(ctx))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func deliveryTraceRecorder(t *testing.T) *tracetest.SpanRecorder {
	t.Helper()
	previous := otel.GetTracerProvider()
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	otel.SetTracerProvider(provider)
	t.Cleanup(func() {
		_ = provider.Shutdown(t.Context())
		otel.SetTracerProvider(previous)
	})
	return recorder
}

func deliveryTraceAttributes(values []attribute.KeyValue) map[string]any {
	out := make(map[string]any, len(values))
	for _, value := range values {
		out[string(value.Key)] = value.Value.AsInterface()
	}
	return out
}
