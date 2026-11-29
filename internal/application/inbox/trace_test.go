package inbox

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

func TestInboxMaterializeTraceContinuesDurableProducerWithSafeSelector(t *testing.T) {
	recorder := inboxTraceRecorder(t)
	traceID, _ := trace.TraceIDFromHex("4bf92f3577b34da6a3ce929d0e0e4736")
	spanID, _ := trace.SpanIDFromHex("00f067aa0ba902b7")
	producer := trace.ContextWithSpanContext(t.Context(), trace.NewSpanContext(trace.SpanContextConfig{TraceID: traceID, SpanID: spanID, TraceFlags: trace.FlagsSampled}))
	producer = requestcontext.WithOwnerExecutionID(producer, "event-42")
	durable, err := json.Marshal(telemetry.CaptureAsyncLink(producer))
	if err != nil {
		t.Fatal(err)
	}
	event := Event{EventID: "event-42", TraceContext: durable, AttemptCount: 1, UpdatedAt: time.Now().UTC().Add(-time.Second).Format(time.RFC3339Nano)}
	_, span := startInboxMaterializeTrace(t.Context(), event, time.Now().UTC())
	finishInboxMaterializeTrace(span, nil)

	ended := recorder.Ended()
	if len(ended) != 1 {
		t.Fatalf("ended spans=%d", len(ended))
	}
	observed := ended[0]
	if observed.Name() != inboxMaterializeOperation || observed.SpanKind() != trace.SpanKindConsumer || observed.Parent().TraceID() != traceID || observed.Parent().SpanID() != spanID {
		t.Fatalf("span name=%q kind=%v parent=%v", observed.Name(), observed.SpanKind(), observed.Parent())
	}
	attributes := traceAttributes(observed.Attributes())
	if attributes["domainry.execution_id"] != "event-42" || attributes["domainry.content.reference"] != monitoringmodel.ContentReference("event", "event-42") || attributes["domainry.attempt"] != int64(2) || attributes["domainry.outcome"] != "materialized" {
		t.Fatalf("attributes=%v", attributes)
	}
}

func inboxTraceRecorder(t *testing.T) *tracetest.SpanRecorder {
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

func traceAttributes(values []attribute.KeyValue) map[string]any {
	out := make(map[string]any, len(values))
	for _, value := range values {
		out[string(value.Key)] = value.Value.AsInterface()
	}
	return out
}
