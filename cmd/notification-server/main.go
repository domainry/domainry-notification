package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	_ "github.com/go-sql-driver/mysql"
	_ "github.com/jackc/pgx/v5/stdlib"
	_ "modernc.org/sqlite"

	"github.com/domainry/domainry-foundation/httpresponse"
	"github.com/domainry/domainry-foundation/logging"
	"github.com/domainry/domainry-foundation/processhost"
	"github.com/domainry/domainry-foundation/telemetry"
	monitoringsdk "github.com/domainry/domainry-monitoring-sdk"
	monitoringcontract "github.com/domainry/domainry-monitoring-sdk/contract"
	monitoringmodulehost "github.com/domainry/domainry-monitoring-sdk/modulehost"
	monitoringopenmetrics "github.com/domainry/domainry-monitoring-sdk/openmetrics"
	monitoringtargethttp "github.com/domainry/domainry-monitoring-sdk/targethttp"
	"github.com/domainry/domainry-notification-sdk/deliverygateway"
	"github.com/domainry/domainry-notification-sdk/modulehost"
	server "github.com/domainry/domainry-notification/internal/assembly/saas"
	sqlstore "github.com/domainry/domainry-notification/internal/infrastructure/persistence"
	"github.com/domainry/domainry-notification/internal/infrastructure/persistence/database/artifactkernel"
	notificationhttp "github.com/domainry/domainry-notification/internal/transport/http/saas"
	ormsqlite "github.com/domainry/domainry-orm/sqlite"
)

func main() {
	if run() != nil {
		os.Exit(1)
	}
}

func run() (runErr error) {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	config, err := configurationFromEnvironment()
	if err != nil {
		logging.ReportBootstrapFailure("domainry-notification", err, logging.Failure{Stage: "configuration_load"})
		return err
	}
	observability, err := processhost.Open(ctx, processhost.Config{ServiceName: "domainry-notification", ServiceVersion: config.telemetry.ServiceVersion, Telemetry: config.telemetry})
	if err != nil {
		return err
	}
	started := false
	startupFailure := logging.Failure{Stage: "database_initialize", Dependency: "notification_database"}
	defer func() {
		if !started && runErr != nil {
			observability.StartFailed(context.Background(), runErr, startupFailure)
			runErr = errors.Join(runErr, observability.Close(context.Background(), nil))
			return
		}
		runErr = observability.Finish(context.Background(), nil, runErr)
	}()
	database, err := openOwnedDatabase(ctx, config)
	if err != nil {
		return err
	}
	startupFailure = logging.Failure{Stage: "persistence_initialize", Dependency: "notification_database"}
	persistence, err := server.NewSQLPersistence(server.SQLPersistenceOptions{Database: database, Driver: config.storeDriver, Schema: config.databaseSchema, OwnsDatabase: true})
	if err != nil {
		_ = database.Close()
		return err
	}
	startupFailure = logging.Failure{Stage: "artifact_storage_initialize", Dependency: "artifact_storage"}
	artifactContent, err := artifactkernel.NewContentFiles(config.artifactStoragePath)
	if err != nil {
		_ = persistence.Close()
		return err
	}
	defer artifactContent.Close()
	startupFailure = logging.Failure{Stage: "delivery_gateway_initialize", Dependency: "delivery_gateway"}
	remoteGateway, err := deliverygateway.NewRemote(deliverygateway.RemoteConfig{BaseURL: config.deliveryGatewayURL, ServiceCredential: config.deliveryGatewayCredential, RequestTimeout: config.deliveryGatewayTimeout, MaxAttempts: config.deliveryGatewayAttempts})
	if err != nil {
		_ = persistence.Close()
		return err
	}
	startupFailure = logging.Failure{Stage: "application_factory_initialize"}
	applications, err := server.NewSQLApplicationFactory(server.SQLApplicationFactoryOptions{Persistence: persistence, Catalog: config.catalog, WorkerID: config.workerID, RemoteDeliveryGateway: remoteGateway, ArtifactContent: artifactContent})
	if err != nil {
		_ = persistence.Close()
		return err
	}
	metrics := notificationhttp.NewOperationalMetrics()
	startupFailure = logging.Failure{Stage: "module_assembly"}
	runtime, err := server.Open(ctx, server.Options{Identity: server.IdentityOptionsFromEnvironment(), Applications: applications, Workers: server.WorkerOptions{PollInterval: config.workerPollInterval, BatchSize: config.workerBatchSize}, Metrics: metrics})
	if err != nil {
		_ = applications.Close(ctx)
		return err
	}
	defer runtime.Close(context.Background())
	monitoringProvider := runtime.MonitoringProvider()
	if monitoringProvider == nil {
		return fmt.Errorf("Notification standalone monitoring provider is required")
	}
	monitoringHost := standaloneMonitoringHost{
		identity: monitoringcontract.Identity{ServiceName: "domainry-notification", ServiceVersion: config.telemetry.ServiceVersion},
		provider: monitoringProvider,
	}
	if monitoringHost.identity.ServiceVersion == "" {
		monitoringHost.identity.ServiceVersion = "dev"
	}
	if err = observability.RegisterMetricsProvider(processhost.MetricsProviderFunc(func(metricsCtx context.Context, writer io.Writer) error {
		if _, writeErr := io.WriteString(writer, metrics.Prometheus()); writeErr != nil {
			return writeErr
		}
		return monitoringopenmetrics.WriteHost(metricsCtx, writer, config.runtimeID, monitoringHost)
	})); err != nil {
		return err
	}
	monitoringTarget, err := monitoringtargethttp.New(monitoringtargethttp.Config{
		Application: monitoringsdk.ApplicationRef{RuntimeID: config.runtimeID}, Host: monitoringHost, Token: config.operationsAccessToken,
	})
	if err != nil {
		return err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /live", func(response http.ResponseWriter, _ *http.Request) { response.WriteHeader(http.StatusNoContent) })
	mux.HandleFunc("GET /ready", func(response http.ResponseWriter, request *http.Request) {
		if !runtime.Ready() {
			httpresponse.WriteError(response, request, httpresponse.Failure{Status: http.StatusServiceUnavailable, Code: "notification.not_ready"})
			return
		}
		response.WriteHeader(http.StatusNoContent)
	})
	mux.Handle("/", runtime.Handler())
	httpServer := &http.Server{Addr: config.httpAddress, Handler: notificationHTTPHandler(notificationhttp.ObserveHTTP(mux, metrics), monitoringTarget.Routes(), observability), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second}
	startupFailure = logging.Failure{Stage: "listener_bind", Dependency: "public_listener"}
	listener, err := net.Listen("tcp", config.httpAddress)
	if err != nil {
		return err
	}
	serveErrors := make(chan error, 1)
	go func() { serveErrors <- httpServer.Serve(listener) }()
	started = true
	observability.Started(ctx, map[string]any{"listener_group": "public"})
	select {
	case <-ctx.Done():
		observability.Stopping(context.Background(), map[string]any{"reason": "signal"})
		shutdownContext, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		return httpServer.Shutdown(shutdownContext)
	case err := <-serveErrors:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}

type configuration struct {
	httpAddress, sqlDriver, databaseDSN, databaseSchema string
	artifactStoragePath                                 string
	storeDriver                                         sqlstore.Driver
	databaseMaxOpen, databaseMaxIdle                    int
	databaseConnLifetime                                time.Duration
	databaseLockTimeout                                 time.Duration
	deliveryGatewayURL, deliveryGatewayCredential       string
	deliveryGatewayTimeout                              time.Duration
	deliveryGatewayAttempts                             int
	workerID                                            string
	workerPollInterval                                  time.Duration
	workerBatchSize                                     int
	runtimeID, operationsAccessToken                    string
	catalog                                             modulehost.Catalog
	telemetry                                           telemetry.Config
}

func configurationFromEnvironment() (configuration, error) {
	value := configuration{
		httpAddress: env("NOTIFICATION_HTTP_ADDRESS", ":8080"), databaseDSN: strings.TrimSpace(os.Getenv("NOTIFICATION_DATABASE_DSN")), databaseSchema: strings.TrimSpace(os.Getenv("NOTIFICATION_DATABASE_SCHEMA")),
		artifactStoragePath: strings.TrimSpace(os.Getenv("NOTIFICATION_ARTIFACT_STORAGE_PATH")),
		databaseMaxOpen:     20, databaseMaxIdle: 10, databaseConnLifetime: 30 * time.Minute, databaseLockTimeout: 5 * time.Second,
		deliveryGatewayURL: strings.TrimSpace(os.Getenv("NOTIFICATION_DELIVERY_GATEWAY_URL")), deliveryGatewayCredential: strings.TrimSpace(os.Getenv("NOTIFICATION_DELIVERY_GATEWAY_SERVICE_CREDENTIAL")), deliveryGatewayTimeout: 10 * time.Second, deliveryGatewayAttempts: 3,
		workerID: strings.TrimSpace(os.Getenv("NOTIFICATION_WORKER_ID")), workerPollInterval: time.Second, workerBatchSize: 100,
		runtimeID: strings.TrimSpace(os.Getenv("NOTIFICATION_RUNTIME_ID")), operationsAccessToken: strings.TrimSpace(os.Getenv("NOTIFICATION_OPERATIONS_ACCESS_TOKEN")),
		telemetry: telemetry.Config{ServiceName: "domainry-notification", ServiceVersion: strings.TrimSpace(os.Getenv("NOTIFICATION_SERVICE_VERSION")), Exporter: env("NOTIFICATION_TELEMETRY_EXPORTER", "none"), Endpoint: strings.TrimSpace(os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT")), Headers: telemetryHeaders(os.Getenv("OTEL_EXPORTER_OTLP_HEADERS")), Insecure: strings.EqualFold(strings.TrimSpace(os.Getenv("OTEL_EXPORTER_OTLP_INSECURE")), "true"), SampleRatio: 1, ExportTimeout: 10 * time.Second},
	}
	if raw := strings.TrimSpace(os.Getenv("OTEL_TRACES_SAMPLER_ARG")); raw != "" {
		ratio, parseErr := strconv.ParseFloat(raw, 64)
		if parseErr != nil || ratio <= 0 || ratio > 1 {
			return configuration{}, fmt.Errorf("OTEL_TRACES_SAMPLER_ARG must be greater than 0 and at most 1")
		}
		value.telemetry.SampleRatio = ratio
	}
	switch strings.ToLower(env("NOTIFICATION_DATABASE_DRIVER", "sqlite")) {
	case "sqlite":
		value.storeDriver, value.sqlDriver = sqlstore.SQLite, "sqlite"
		if value.databaseDSN == "" {
			value.databaseDSN = "runtime.db"
		}
	case "postgres", "postgresql", "pgx":
		value.storeDriver, value.sqlDriver = sqlstore.Postgres, "pgx"
	case "mysql":
		value.storeDriver, value.sqlDriver = sqlstore.MySQL, "mysql"
	default:
		return configuration{}, fmt.Errorf("NOTIFICATION_DATABASE_DRIVER must be sqlite, postgres or mysql")
	}
	if value.databaseDSN == "" || value.artifactStoragePath == "" || value.deliveryGatewayURL == "" || value.deliveryGatewayCredential == "" || value.workerID == "" || value.runtimeID == "" || value.operationsAccessToken == "" {
		return configuration{}, fmt.Errorf("Notification SaaS database, Artifact storage, Delivery Gateway, worker, Runtime identity and operations access configuration are required")
	}
	catalogFile := strings.TrimSpace(os.Getenv("NOTIFICATION_CATALOG_FILE"))
	if catalogFile == "" {
		return configuration{}, fmt.Errorf("NOTIFICATION_CATALOG_FILE is required")
	}
	raw, err := os.ReadFile(catalogFile)
	if err != nil {
		return configuration{}, fmt.Errorf("read Notification catalog: %w", err)
	}
	if err := json.Unmarshal(raw, &value.catalog); err != nil {
		return configuration{}, fmt.Errorf("decode Notification catalog: %w", err)
	}
	if strings.TrimSpace(value.catalog.DefaultLocale) == "" {
		return configuration{}, fmt.Errorf("Notification catalog default locale is required")
	}
	return value, nil
}

type standaloneMonitoringHost struct {
	identity monitoringcontract.Identity
	provider monitoringmodulehost.Provider
}

func (host standaloneMonitoringHost) Identity() monitoringcontract.Identity { return host.identity }
func (host standaloneMonitoringHost) Providers() []monitoringmodulehost.Provider {
	return []monitoringmodulehost.Provider{host.provider}
}

func notificationHTTPHandler(public, operations http.Handler, observability *processhost.Host) http.Handler {
	if public == nil {
		public = http.NotFoundHandler()
	}
	if operations == nil {
		operations = http.NotFoundHandler()
	}
	if observability != nil {
		public = observability.Handler("public", public)
		operations = observability.Handler("ops", operations)
	}
	return http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/metrics", monitoringsdk.InternalDescriptorPath, monitoringsdk.InternalSnapshotPath:
			operations.ServeHTTP(response, request)
		default:
			public.ServeHTTP(response, request)
		}
	})
}

func openOwnedDatabase(ctx context.Context, config configuration) (*sql.DB, error) {
	dsn := config.databaseDSN
	var sqliteConfig ormsqlite.OwnedConnectionConfig
	if config.storeDriver == sqlstore.SQLite {
		normalized := strings.ToLower(strings.TrimSpace(dsn))
		if normalized == ":memory:" || strings.Contains(normalized, "mode=memory") {
			return nil, fmt.Errorf("Notification SQLite requires a file database")
		}
		sqliteConfig = ormsqlite.DefaultOwnedConnectionConfig(dsn)
		sqliteConfig.BusyTimeout = config.databaseLockTimeout
		sqliteConfig.MaxOpenConnections = config.databaseMaxOpen
		sqliteConfig.MaxIdleConnections = config.databaseMaxIdle
		resolved, err := sqliteConfig.DSN()
		if err != nil {
			return nil, fmt.Errorf("configure Notification SQLite database: %w", err)
		}
		dsn = resolved
	}
	database, err := telemetry.OpenObservedSQL(config.sqlDriver, dsn, "runtime", nil)
	if err != nil {
		return nil, fmt.Errorf("open Notification SaaS database: %w", err)
	}
	fail := func(err error) (*sql.DB, error) {
		_ = database.Close()
		return nil, err
	}
	if config.storeDriver == sqlstore.SQLite {
		if err := ormsqlite.InitializeOwned(ctx, database, sqliteConfig); err != nil {
			return fail(fmt.Errorf("initialize Notification SQLite database: %w", err))
		}
	} else {
		database.SetMaxOpenConns(config.databaseMaxOpen)
		database.SetMaxIdleConns(config.databaseMaxIdle)
	}
	database.SetConnMaxLifetime(config.databaseConnLifetime)
	return database, nil
}

func telemetryHeaders(raw string) map[string]string {
	result := map[string]string{}
	for _, entry := range strings.Split(raw, ",") {
		key, value, found := strings.Cut(entry, "=")
		if key = strings.TrimSpace(key); found && key != "" {
			result[key] = strings.TrimSpace(value)
		}
	}
	return result
}

func env(key, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(key)); value != "" {
		return value
	}
	return fallback
}
