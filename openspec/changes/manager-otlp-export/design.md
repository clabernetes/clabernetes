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

- **Traces are per unit of work.** One trace for each reconcile, with its API requests; one span
  for preparation, connectivity setup and each applied revision, not for every resync tick.
- **Device Pods get no credentials.** Only `OTEL_*` variables without headers, certificates or
  keys are copied, because lab users own those namespaces.

## Non-Goals

- Device and NOS console output, and commands run inside a device container: exporting them would
  mean adding variables to the device's own environment.
- Replacing stdout and stderr logging.
