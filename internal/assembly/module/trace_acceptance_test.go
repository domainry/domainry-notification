package module

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/domainry/domainry-foundation/telemetry"
	"go.opentelemetry.io/otel"
)

func TestNotificationTraceHTTPAcceptance(t *testing.T) {
	if os.Getenv("NOTIFICATION_MONITORING_TRACE_ACCEPTANCE") != "1" {
		t.Skip("set NOTIFICATION_MONITORING_TRACE_ACCEPTANCE=1 to export the trace acceptance run")
	}
	endpoint := strings.TrimSpace(os.Getenv("NOTIFICATION_MONITORING_OTLP_ENDPOINT"))
	if endpoint == "" {
		t.Fatal("NOTIFICATION_MONITORING_OTLP_ENDPOINT is required")
	}
	previousProvider := otel.GetTracerProvider()
	shutdown, err := telemetry.Initialize(t.Context(), telemetry.Config{
		ServiceName: "domainry-notification", ServiceVersion: "trace-acceptance",
		Exporter: telemetry.ExporterOTLPHTTP, Endpoint: endpoint, Insecure: true, SampleRatio: 1, ExportTimeout: 10 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if shutdownErr := shutdown(context.Background()); shutdownErr != nil {
			t.Error(shutdownErr)
		}
		otel.SetTracerProvider(previousProvider)
	}()

	host := newIntegrationHost(t)
	host.catalog.EventTypes[0].AudienceResolvers = []string{"acceptance-failure"}
	binding, err := NewFactory(Options{}).OpenModule(t.Context(), integrationApplication(), host)
	if err != nil {
		t.Fatal(err)
	}
	workers, local := binding.LocalWorkers()
	if !local || workers == nil {
		t.Fatal("notification module did not expose local workers")
	}
	var eventID string
	handler := telemetry.HTTPRoute("POST /notification/v1/intents", http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		intent := integrationIntent()
		intent.SourceEventID = "invoice-trace-acceptance:due"
		intent.DedupeKey = intent.SourceEventID
		intent.RecipientUserIDs = nil
		intent.AudienceResolverKeys = []string{"acceptance-failure"}
		event, created, publishErr := binding.Publisher().PublishIntent(request.Context(), intent)
		if publishErr != nil || !created {
			http.Error(writer, "publish notification intent: "+strings.TrimSpace(errorText(publishErr)), http.StatusInternalServerError)
			return
		}
		eventID = event.EventID
		writer.WriteHeader(http.StatusAccepted)
	}))
	server := httptest.NewServer(telemetry.HTTPServerMiddleware(telemetry.HTTPServerConfig{
		TracerName: "github.com/domainry/domainry-notification/acceptance", ListenerGroup: "acceptance",
	}, handler))
	defer server.Close()

	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+"/notification/v1/intents", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusAccepted || eventID == "" {
		t.Fatalf("notification HTTP status=%d event_id=%q", response.StatusCode, eventID)
	}
	if processed, processErr := workers.ProcessDueInboxEvents(t.Context(), 1); processErr != nil || processed != 0 {
		t.Fatalf("failed notification event processed=%d err=%v", processed, processErr)
	}
	var status, traceContext string
	var attempt int
	if err = host.database.QueryRowContext(t.Context(), `SELECT status,attempt_count,trace_context FROM _notification_events WHERE event_id=?`, eventID).Scan(&status, &attempt, &traceContext); err != nil {
		t.Fatal(err)
	}
	traceID := strings.TrimSpace(response.Header.Get(telemetry.RequestIDHeader))
	if len(traceID) != 32 || status != "queued" || attempt != 1 || !strings.Contains(traceContext, traceID) {
		t.Fatalf("trace=%q event=%q status=%q attempt=%d trace_context=%q", traceID, eventID, status, attempt, traceContext)
	}
	t.Logf("monitoring trace acceptance trace_id=%s execution_id=%s attempt=%d", traceID, eventID, attempt)
}

func errorText(err error) string {
	if err == nil {
		return "not created"
	}
	return err.Error()
}
