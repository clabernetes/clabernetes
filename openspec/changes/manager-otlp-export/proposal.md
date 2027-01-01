## Why

The manager writes its logs to stdout and serves controller metrics only on
`127.0.0.1:9090` with diagnostics on. A cluster that collects telemetry over OpenTelemetry has to
scrape and parse both from outside, and cannot get the metrics at all in a default install.

## What Changes

- The manager exports its logs and its existing controller-runtime metrics over OTLP when the
  standard `OTEL_*` variables name an endpoint. Nothing changes when they do not.
- The chart gains `manager.extraEnv`, empty by default, to set those variables.

## Capabilities

### New Capabilities

- `manager-telemetry`: optional OTLP export of the manager's logs and metrics.

### Modified Capabilities

None.

## Impact

New Go dependencies: the OpenTelemetry log and metric SDKs, their OTLP exporters and the
Prometheus bridge. No API or CRD change. The connectivity sidecar, planner pool and clicker are
not covered.
