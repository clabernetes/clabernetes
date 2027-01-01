---
title: Telemetry
---

The manager can send its logs and controller metrics to an OpenTelemetry collector over OTLP. It is
off unless an endpoint is set, and the logs stay on stdout as before.

```yaml
manager:
  extraEnv:
    - name: OTEL_EXPORTER_OTLP_ENDPOINT
      value: http://otel-collector.observability:4318
```

The standard
[OTLP exporter variables](https://opentelemetry.io/docs/specs/otel/protocol/exporter/) apply,
including headers, TLS and per-signal endpoints. `OTEL_EXPORTER_OTLP_PROTOCOL` is `http/protobuf`
(the default, port 4318) or `grpc` (port 4317). `OTEL_LOGS_EXPORTER=none` or
`OTEL_METRICS_EXPORTER=none` turns one signal off. `service.name` is `clabernetes-manager` unless
`OTEL_SERVICE_NAME` is set.

`service.instance.id` is the Pod name. Log records carry the logger name as `logger.name`. Metrics are those of the controller-runtime
registry, with their Prometheus names. Controller metrics come from the replica that leads.

The connectivity sidecar, planner pool and clicker do not export telemetry.

The endpoint is a URL with its scheme. Only OTLP is supported: naming another exporter turns that
signal off. Metrics are always cumulative, as Prometheus counts them, so the temporality and
histogram aggregation variables have no effect.

A collector that is away does not slow the manager while it runs. At exit, including the end of the
init container, the manager waits up to five seconds to send what is queued.
