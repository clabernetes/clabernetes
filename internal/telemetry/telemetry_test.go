package telemetry_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	clabernetesinternaltelemetry "github.com/clabernetes/clabernetes/internal/telemetry"
	"github.com/prometheus/client_golang/prometheus"
)

type collector struct {
	lock   sync.Mutex
	bodies map[string]string
}

func (c *collector) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)

	c.lock.Lock()
	defer c.lock.Unlock()

	c.bodies[r.URL.Path] += string(body)

	w.Header().Set("Content-Type", "application/x-protobuf")
}

func TestNothingWithoutEndpoint(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")

	telemetry, err := clabernetesinternaltelemetry.Start(
		t.Context(),
		"test",
		prometheus.NewRegistry(),
	)
	if err != nil {
		t.Fatal(err)
	}

	if options := telemetry.LoggingOptions(); len(options) != 0 {
		t.Fatalf("got %d logging options, want none", len(options))
	}

	telemetry.Shutdown()
}

// TestMetricsOfTheGathererAreSent checks that what the process already counts reaches the
// collector without new instruments.
func TestMetricsOfTheGathererAreSent(t *testing.T) {
	received := &collector{bodies: map[string]string{}}
	server := httptest.NewServer(received)

	defer server.Close()

	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", server.URL)
	t.Setenv("POD_NAME", "manager-7")

	registry := prometheus.NewRegistry()
	counter := prometheus.NewCounter(prometheus.CounterOpts{Name: "c9s_test_total", Help: "test"})
	registry.MustRegister(counter)
	counter.Inc()

	telemetry, err := clabernetesinternaltelemetry.Start(t.Context(), "test-service", registry)
	if err != nil {
		t.Fatal(err)
	}

	telemetry.Shutdown()

	received.lock.Lock()
	defer received.lock.Unlock()

	for _, want := range []string{"c9s_test_total", "test-service", "service.instance.id", "manager-7"} {
		if !strings.Contains(received.bodies["/v1/metrics"], want) {
			t.Errorf("metrics request does not carry %q", want)
		}
	}
}

func TestUnknownProtocolIsRefused(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://127.0.0.1:1")
	t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", "http/json")

	_, err := clabernetesinternaltelemetry.Start(t.Context(), "test", prometheus.NewRegistry())
	if err == nil || !strings.Contains(err.Error(), "http/json") {
		t.Fatalf("got %v, want an error naming the protocol", err)
	}
}

// TestBadSettingOfOneSignalKeepsTheOther also covers a malformed resource attribute, which must not
// turn telemetry off.
func TestBadSettingOfOneSignalKeepsTheOther(t *testing.T) {
	received := &collector{bodies: map[string]string{}}
	server := httptest.NewServer(received)

	defer server.Close()

	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", server.URL)
	t.Setenv("OTEL_EXPORTER_OTLP_LOGS_PROTOCOL", "http/json")
	t.Setenv("OTEL_RESOURCE_ATTRIBUTES", "no-equals-sign")

	registry := prometheus.NewRegistry()
	registry.MustRegister(prometheus.NewGauge(prometheus.GaugeOpts{Name: "c9s_up", Help: "test"}))

	telemetry, err := clabernetesinternaltelemetry.Start(t.Context(), "test", registry)
	if err == nil {
		t.Fatal("want the bad settings reported")
	}

	telemetry.Shutdown()

	received.lock.Lock()
	defer received.lock.Unlock()

	if !strings.Contains(received.bodies["/v1/metrics"], "c9s_up") {
		t.Errorf("metrics were not sent, error was %v", err)
	}
}

func TestShutdownIsBoundedWhenTheCollectorDoesNotAnswer(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		<-release
	}))

	defer server.Close()
	defer close(release)

	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", server.URL)

	registry := prometheus.NewRegistry()
	registry.MustRegister(prometheus.NewGauge(prometheus.GaugeOpts{Name: "c9s_up", Help: "test"}))

	telemetry, err := clabernetesinternaltelemetry.Start(t.Context(), "test", registry)
	if err != nil {
		t.Fatal(err)
	}

	start := time.Now()

	telemetry.Shutdown()

	if took := time.Since(start); took > 7*time.Second {
		t.Fatalf("shutdown took %s", took)
	}
}
