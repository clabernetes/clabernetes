package telemetry_test

import (
	"net/http/httptest"
	"strings"
	"testing"

	clabernetesinternaltelemetry "github.com/clabernetes/clabernetes/internal/telemetry"
	claberneteslogging "github.com/clabernetes/clabernetes/logging"
	"github.com/prometheus/client_golang/prometheus"
)

// TestLogsAreSent goes through the global logging Manager, which can be initialised once per test
// binary, so it is the only test that does.
func TestLogsAreSent(t *testing.T) {
	received := &collector{bodies: map[string]string{}}
	server := httptest.NewServer(received)

	defer server.Close()

	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", server.URL)

	telemetry, err := clabernetesinternaltelemetry.Start(
		t.Context(),
		"test",
		prometheus.NewRegistry(),
	)
	if err != nil {
		t.Fatal(err)
	}

	claberneteslogging.InitManager(telemetry.LoggingOptions()...)

	logger := claberneteslogging.GetManager().MustRegisterAndGetLogger("otlp-test", "info")
	logger.Warnf("wire %s dropped frames", "eth1")
	logger.Debug("below the level")

	claberneteslogging.GetManager().Flush()

	received.lock.Lock()
	defer received.lock.Unlock()

	body := received.bodies["/v1/logs"]

	for _, want := range []string{"wire eth1 dropped frames", "otlp-test", "WARN"} {
		if !strings.Contains(body, want) {
			t.Errorf("logs request does not carry %q", want)
		}
	}

	if strings.Contains(body, "below the level") {
		t.Error("a record below the logger level was sent")
	}
}
