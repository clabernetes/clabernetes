## Context

All manager messages, including klog and controller-runtime's, pass through the `logging` Manager.
Controller metrics are already registered in controller-runtime's Prometheus registry.

## Decisions

- **Reuse what exists.** A record sink on the logging Manager keeps the logger name and level,
  which a parser of stdout would have to guess. The Prometheus bridge reads the existing registry,
  so there are no new instruments and no second set of metric names.
- **Standard configuration only.** The exporters read the `OTEL_*` variables themselves. No chart
  values or flags duplicate them.
- **Never in the way.** Export is batched and asynchronous. A configuration error is logged and the
  manager runs without that signal. Flushing at exit is bounded to five seconds.

## Non-Goals

- Traces: the manager has no spans today.
- The connectivity sidecar: it writes to stderr directly and runs in device Pods, so covering it
  changes both its logging and the rendered Deployments. That is a separate change.
