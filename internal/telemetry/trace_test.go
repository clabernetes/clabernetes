package telemetry_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	clabernetesinternaltelemetry "github.com/clabernetes/clabernetes/internal/telemetry"
	apimachinerytypes "k8s.io/apimachinery/pkg/types"
	ctrlruntimereconcile "sigs.k8s.io/controller-runtime/pkg/reconcile"
)

// TestReconcileAndItsAPIRequestsAreTraced checks the spans that reach a collector: one per
// reconcile, one for a request made within it and none for a request outside it.
func TestReconcileAndItsAPIRequestsAreTraced(t *testing.T) {
	received := &collector{bodies: map[string]string{}}
	server := httptest.NewServer(received)

	defer server.Close()

	var traced []string

	api := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		traced = append(traced, r.URL.Path+" "+r.Header.Get("Traceparent"))
	}))

	defer api.Close()

	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", server.URL)

	telemetry, err := clabernetesinternaltelemetry.Start(t.Context(), "test", nil)
	if err != nil {
		t.Fatal(err)
	}

	client := &http.Client{Transport: clabernetesinternaltelemetry.Transport(http.DefaultTransport)}

	get := func(ctx context.Context, path string) {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, api.URL+path, http.NoBody)
		if err != nil {
			t.Fatal(err)
		}

		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}

		_ = response.Body.Close()
	}

	get(t.Context(), "/outside")

	reconciler := clabernetesinternaltelemetry.Reconciler("demo", ctrlruntimereconcile.Func(
		func(ctx context.Context, _ ctrlruntimereconcile.Request) (
			ctrlruntimereconcile.Result, error,
		) {
			get(ctx, "/inside")

			return ctrlruntimereconcile.Result{}, nil
		},
	))

	_, err = reconciler.Reconcile(t.Context(), ctrlruntimereconcile.Request{
		NamespacedName: apimachinerytypes.NamespacedName{Namespace: "lab", Name: "r1"},
	})
	if err != nil {
		t.Fatal(err)
	}

	telemetry.Shutdown()

	received.lock.Lock()
	defer received.lock.Unlock()

	for _, want := range []string{"reconcile demo", "HTTP GET"} {
		if !strings.Contains(received.bodies["/v1/traces"], want) {
			t.Errorf("traces do not carry %q", want)
		}
	}

	if len(traced) != 2 || strings.TrimSpace(traced[0]) != "/outside" ||
		!strings.HasPrefix(traced[1], "/inside 00-") {
		t.Errorf("only the request within a span should carry a trace, got %q", traced)
	}
}

func TestPodEnvironmentCarriesNoCredentials(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")

	if got := clabernetesinternaltelemetry.PodEnvironment(); got != nil {
		t.Fatalf("got %v without an endpoint, want nothing", got)
	}

	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://collector:4318")
	t.Setenv("OTEL_EXPORTER_OTLP_HEADERS", "authorization=secret")
	t.Setenv("OTEL_EXPORTER_OTLP_LOGS_HEADERS", "authorization=secret")
	t.Setenv("OTEL_EXPORTER_OTLP_CLIENT_KEY", "/tls/key")
	t.Setenv("OTEL_EXPORTER_OTLP_CERTIFICATE", "/tls/ca")

	names := make([]string, 0, 1)
	for _, variable := range clabernetesinternaltelemetry.PodEnvironment() {
		names = append(names, variable.Name)
	}

	if strings.Join(names, ",") != "OTEL_EXPORTER_OTLP_ENDPOINT" {
		t.Fatalf("got %v", names)
	}
}

// TestRecordsNameTheirPod checks what a collector needs to tag a helper's records by its namespace.
func TestRecordsNameTheirPod(t *testing.T) {
	received := &collector{bodies: map[string]string{}}
	server := httptest.NewServer(received)

	defer server.Close()

	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", server.URL)
	t.Setenv("C9S_POD_NAMESPACE", "c9s-lab-seven")
	t.Setenv("C9S_POD_NAME", "r1-abc12")

	telemetry, err := clabernetesinternaltelemetry.Start(t.Context(), "test", nil)
	if err != nil {
		t.Fatal(err)
	}

	_, span := clabernetesinternaltelemetry.StartSpan(t.Context(), "work")
	clabernetesinternaltelemetry.EndSpan(span, nil)
	telemetry.Shutdown()

	received.lock.Lock()
	defer received.lock.Unlock()

	for _, want := range []string{"k8s.namespace.name", "c9s-lab-seven", "k8s.pod.name"} {
		if !strings.Contains(received.bodies["/v1/traces"], want) {
			t.Errorf("the resource does not carry %q", want)
		}
	}
}
