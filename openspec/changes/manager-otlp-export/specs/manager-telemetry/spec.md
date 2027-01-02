## ADDED Requirements

### Requirement: OTLP export is opt-in

The manager SHALL export telemetry only when an OTLP endpoint is configured for the signal.

#### Scenario: No endpoint

- **WHEN** no `OTEL_EXPORTER_OTLP_*ENDPOINT` variable is set
- **THEN** the manager opens no telemetry connection and its stdout output is unchanged

### Requirement: Existing logs and metrics are exported

The manager SHALL export the records it logs, with logger name and severity, and the metrics of the
controller-runtime registry.

#### Scenario: Endpoint configured

- **WHEN** `OTEL_EXPORTER_OTLP_ENDPOINT` names a collector
- **THEN** the collector receives the manager's log records and controller metrics with
  `service.name` `clabernetes-manager`, and stdout still carries the logs

#### Scenario: Collector unreachable

- **WHEN** the configured collector does not answer
- **THEN** the manager starts and reconciles as it does without one
- **AND** its exit waits at most five seconds for the flush

### Requirement: Work is traced

The manager, the device Pod helpers and the clicker SHALL export a span for each unit of work.

#### Scenario: A topology is deployed

- **WHEN** an endpoint is configured and a topology is applied
- **THEN** the collector receives reconcile spans of the manager and spans of each device Pod's
  preparation and connectivity setup

### Requirement: Device Pods export without credentials

The manager SHALL copy its `OTEL_*` variables to the helper containers of device Pods, except those
with headers, certificates or keys.

#### Scenario: Collector that needs a header

- **WHEN** `OTEL_EXPORTER_OTLP_HEADERS` is set on the manager
- **THEN** no device Pod carries it

#### Scenario: No endpoint

- **WHEN** no endpoint is configured
- **THEN** rendered device Pods are the same as before
