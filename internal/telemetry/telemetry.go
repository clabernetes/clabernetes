// Package telemetry exports the logs and metrics that a clabernetes process already has over
// OTLP. It does nothing unless the standard OTEL_* environment variables name an endpoint. Export
// is asynchronous and a collector that is away drops telemetry. Only the flush at exit waits for
// it, for at most five seconds.
package telemetry

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	clabernetesconstants "github.com/clabernetes/clabernetes/constants"
	claberneteslogging "github.com/clabernetes/clabernetes/logging"
	"github.com/prometheus/client_golang/prometheus"
	prometheusbridge "go.opentelemetry.io/contrib/bridges/prometheus"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploggrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploghttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetricgrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	otellog "go.opentelemetry.io/otel/log"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
)

const (
	signalLogs    = "LOGS"
	signalMetrics = "METRICS"

	protocolGRPC = "grpc"
	protocolHTTP = "http/protobuf"

	shutdownTimeout = 5 * time.Second

	scopeName = "github.com/clabernetes/clabernetes/logging"
)

// errProtocol is returned for an OTLP protocol that is not supported.
var errProtocol = errors.New("unsupported OTLP protocol")

// Telemetry holds the exporters of one process.
type Telemetry struct {
	logs    *sdklog.LoggerProvider
	metrics *sdkmetric.MeterProvider
	once    sync.Once
}

// Start builds the exporters for the signals that have an endpoint. The metrics are read from
// gatherer. The returned Telemetry is usable, and does nothing, when no signal is configured.
func Start(
	ctx context.Context,
	serviceName string,
	gatherer prometheus.Gatherer,
) (*Telemetry, error) {
	t := &Telemetry{}

	if !enabled(signalLogs) && !enabled(signalMetrics) {
		return t, nil
	}

	// OTEL_SERVICE_NAME and OTEL_RESOURCE_ATTRIBUTES override the defaults
	res, err := resource.New(
		ctx,
		resource.WithAttributes(
			attribute.String("service.name", serviceName),
			// tells the replicas apart, their metrics are otherwise identical series
			attribute.String("service.instance.id", instanceID()),
		),
		resource.WithFromEnv(),
		resource.WithTelemetrySDK(),
	)

	var errs []error

	if err != nil {
		errs = append(errs, fmt.Errorf("telemetry resource: %w", err))

		// a malformed attribute leaves the rest of the resource usable
		if !errors.Is(err, resource.ErrPartialResource) {
			return t, errors.Join(errs...)
		}
	}

	// each signal is set up on its own, so a bad setting of one leaves the other
	if enabled(signalLogs) {
		exporter, err := logExporter(ctx)
		if err != nil {
			errs = append(errs, fmt.Errorf("logs: %w", err))
		} else {
			t.logs = sdklog.NewLoggerProvider(
				sdklog.WithResource(res),
				sdklog.WithProcessor(sdklog.NewBatchProcessor(exporter)),
			)
		}
	}

	if enabled(signalMetrics) {
		exporter, err := metricExporter(ctx)
		if err != nil {
			errs = append(errs, fmt.Errorf("metrics: %w", err))
		} else {
			t.metrics = sdkmetric.NewMeterProvider(
				sdkmetric.WithResource(res),
				sdkmetric.WithReader(sdkmetric.NewPeriodicReader(
					exporter,
					sdkmetric.WithProducer(prometheusbridge.NewMetricProducer(
						prometheusbridge.WithGatherer(gatherer),
					)),
				)),
			)
		}
	}

	return t, errors.Join(errs...)
}

// LoggingOptions returns the options that send the logging Manager's records over OTLP.
func (t *Telemetry) LoggingOptions() []claberneteslogging.Option {
	if t.logs == nil && t.metrics == nil {
		return nil
	}

	var sink func(claberneteslogging.Record)

	if t.logs != nil {
		logger := t.logs.Logger(scopeName)

		sink = func(r claberneteslogging.Record) {
			record := otellog.Record{}
			record.SetTimestamp(time.Now())
			record.SetSeverity(severity(r.Level))
			record.SetSeverityText(strings.ToUpper(r.Level))
			record.SetBody(attribute.StringValue(r.Message))
			record.AddAttributes(attribute.String("logger.name", r.Logger))

			logger.Emit(context.Background(), record)
		}
	}

	return []claberneteslogging.Option{claberneteslogging.WithRecordSink(sink, t.Shutdown)}
}

// Shutdown sends what is still queued and returns within shutdownTimeout, which it takes in full
// when a collector does not answer. The signals are flushed together, so one slow endpoint does not
// cost the other its flush. Only the first call does anything.
func (t *Telemetry) Shutdown() {
	t.once.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()

		var (
			wg                  sync.WaitGroup
			logsErr, metricsErr error
		)

		if t.logs != nil {
			wg.Go(func() { logsErr = t.logs.Shutdown(ctx) })
		}

		if t.metrics != nil {
			wg.Go(func() { metricsErr = t.metrics.Shutdown(ctx) })
		}

		wg.Wait()

		if err := errors.Join(logsErr, metricsErr); err != nil {
			claberneteslogging.StdErrLog("failed flushing telemetry:", err)
		}
	})
}

func severity(level string) otellog.Severity {
	switch level {
	case clabernetesconstants.Debug:
		return otellog.SeverityDebug
	case clabernetesconstants.Warn:
		return otellog.SeverityWarn
	case clabernetesconstants.Critical:
		return otellog.SeverityError
	case clabernetesconstants.Fatal:
		return otellog.SeverityFatal
	default:
		return otellog.SeverityInfo
	}
}

// env reads OTEL_EXPORTER_OTLP_<signal>_<name>, then OTEL_EXPORTER_OTLP_<name>.
func env(signal, name string) string {
	if v := os.Getenv("OTEL_EXPORTER_OTLP_" + signal + "_" + name); v != "" {
		return v
	}

	return os.Getenv("OTEL_EXPORTER_OTLP_" + name)
}

func enabled(signal string) bool {
	// only the OTLP exporter exists here, so any other choice turns the signal off
	selected := os.Getenv("OTEL_" + signal + "_EXPORTER")

	return !strings.EqualFold(os.Getenv("OTEL_SDK_DISABLED"), clabernetesconstants.True) &&
		(selected == "" || strings.EqualFold(selected, "otlp")) &&
		env(signal, "ENDPOINT") != ""
}

// logExporter and metricExporter pick the transport; the exporters read the endpoint, headers, TLS
// and timeout variables themselves.
func logExporter(ctx context.Context) (sdklog.Exporter, error) {
	switch protocol := env(signalLogs, "PROTOCOL"); protocol {
	case "", protocolHTTP:
		return otlploghttp.New(ctx)
	case protocolGRPC:
		return otlploggrpc.New(ctx)
	default:
		return nil, fmt.Errorf("%w: %q", errProtocol, protocol)
	}
}

func metricExporter(ctx context.Context) (sdkmetric.Exporter, error) {
	switch protocol := env(signalMetrics, "PROTOCOL"); protocol {
	case "", protocolHTTP:
		return otlpmetrichttp.New(ctx)
	case protocolGRPC:
		return otlpmetricgrpc.New(ctx)
	default:
		return nil, fmt.Errorf("%w: %q", errProtocol, protocol)
	}
}

// instanceID is the Pod name, or the host name outside a Pod.
func instanceID() string {
	if name := os.Getenv("POD_NAME"); name != "" {
		return name
	}

	name, _ := os.Hostname()

	return name
}
