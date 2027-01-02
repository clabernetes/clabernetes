package telemetry

import (
	"os"
	"slices"
	"strings"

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
