## Why

The manager writes its logs to stdout, the helpers in device Pods write to stderr, and the manager serves controller metrics only on
`127.0.0.1:9090` with diagnostics on. A cluster that collects telemetry over OpenTelemetry has to
scrape and parse both from outside, and cannot get the metrics at all in a default install.

## What Changes

- The manager, the prepare and connectivity containers of device Pods and the clicker export logs
  and traces over OTLP when the standard `OTEL_*` variables name an endpoint. The manager also
  exports its controller-runtime metrics and the connectivity container per-link wire counters.
  Nothing changes when no endpoint is set.
- The charts gain `manager.extraEnv` and the clicker's `extraEnv`, empty by default.

## Capabilities

### New Capabilities

- `manager-telemetry`: optional OTLP export of logs, metrics and traces.

### Modified Capabilities

None.

## Impact

New Go dependencies: the OpenTelemetry SDKs, their OTLP exporters, the Prometheus bridge and the
HTTP instrumentation. No API or CRD change. With an endpoint set, rendered device Pods carry the
non-credential `OTEL_*` variables, which restarts them once.
