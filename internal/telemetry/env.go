package telemetry

import (
	"os"
	"slices"
	"strings"

	"go.opentelemetry.io/otel/attribute"
	k8scorev1 "k8s.io/api/core/v1"
)

// PodEnvironment returns the OTEL_* variables of this process that a Pod it creates needs to export
// to the same collector. Headers, certificates and keys are left out on purpose: they are
// credentials, and device Pods run in namespaces of lab users. It is empty when no endpoint is set,
// so that rendered Pods do not change.
func PodEnvironment() []k8scorev1.EnvVar {
	if !enabled(signalLogs) && !enabled(signalMetrics) && !enabled(signalTraces) {
		return nil
	}

	var environment []k8scorev1.EnvVar

	for _, entry := range os.Environ() {
		name, value, _ := strings.Cut(entry, "=")
		if !strings.HasPrefix(name, "OTEL_") || name == "OTEL_SERVICE_NAME" {
			continue
		}

		if strings.HasSuffix(name, "HEADERS") || strings.HasSuffix(name, "CERTIFICATE") ||
			strings.HasSuffix(name, "_KEY") {
			continue
		}

		environment = append(environment, k8scorev1.EnvVar{Name: name, Value: value})
	}

	slices.SortFunc(environment, func(left, right k8scorev1.EnvVar) int {
		return strings.Compare(left.Name, right.Name)
	})

	return environment
}

// podAttributes names the Pod the process runs in, so that a collector can add what it knows of the
// Pod and its namespace, such as who a lab belongs to.
func podAttributes() []attribute.KeyValue {
	var attributes []attribute.KeyValue

	for key, names := range map[string][]string{
		"k8s.namespace.name": {"C9S_POD_NAMESPACE", "POD_NAMESPACE"},
		"k8s.pod.name":       {"C9S_POD_NAME", "POD_NAME"},
	} {
		for _, name := range names {
			if value := os.Getenv(name); value != "" {
				attributes = append(attributes, attribute.String(key, value))

				break
			}
		}
	}

	return attributes
}
