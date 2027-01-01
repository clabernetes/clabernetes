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
