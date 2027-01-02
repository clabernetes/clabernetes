---
title: Telemetry
---

Clabernetes can send its logs, metrics and traces to an OpenTelemetry collector over OTLP. It is off
unless an endpoint is set, and the logs stay on stdout and stderr as before.

```yaml
manager:
  extraEnv:
    - name: OTEL_EXPORTER_OTLP_ENDPOINT
      value: http://otel-collector.observability:4318
```

The standard
[OTLP exporter variables](https://opentelemetry.io/docs/specs/otel/protocol/exporter/) apply,
including headers, TLS and per-signal endpoints. `OTEL_EXPORTER_OTLP_PROTOCOL` is `http/protobuf`
(the default, port 4318) or `grpc` (port 4317). `OTEL_LOGS_EXPORTER=none`,
`OTEL_METRICS_EXPORTER=none` or `OTEL_TRACES_EXPORTER=none` turns one signal off.
`OTEL_TRACES_SAMPLER` selects the sampler.

## What is exported

| `service.name`        | Logs | Metrics                              | Traces                                              |
| --------------------- | ---- | ------------------------------------ | --------------------------------------------------- |
| `clabernetes-manager` | yes  | the controller-runtime registry      | each reconcile, its API requests, planner requests  |
| `clabernetes-wire`    | yes  | `c9s.wire.frames`, `c9s.wire.dropped_frames` per link | connectivity setup and changes     |
| `clabernetes-prepare` | yes  | none                                 | the preparation of a device Pod                     |
| `clabernetes-clicker` | yes  | none                                 | each run                                            |

`service.instance.id` is the Pod name, and every record names its Pod as `k8s.namespace.name` and
`k8s.pod.name`, so that a collector can add the labels and annotations of the Pod or namespace, for
example who a lab belongs to. Log records of the manager carry the logger name as
`logger.name`. Controller metrics keep their Prometheus names and come from the replica that leads.
The planner pool runs without network access, so the manager reports the requests it makes to it.

The clicker is a separate chart with its own `extraEnv`.

## Device Pods

The manager copies its `OTEL_*` variables to the `prepare` and connectivity containers of the device
Pods it creates, so they must reach the same endpoint from their namespaces. Variables with headers,
certificates and keys are not copied, because those are credentials and the device Pods are in the
namespaces of lab users. A collector that requires them accepts nothing from device Pods.

Setting, changing or removing these variables changes the device Pods and therefore restarts the
devices.

The output of the devices, and of the commands that run inside a device container, is not exported.
Collect the container logs for those.

## Behavior

The endpoint is a URL with its scheme. Only OTLP is supported: naming another exporter turns that
signal off. Metrics are always cumulative, so the temporality and histogram aggregation variables
have no effect.

A collector that is away does not slow clabernetes while it runs. At exit, including the end of an
init container, a process waits up to five seconds to send what is queued.
