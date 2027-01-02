package cli

import (
	"context"

	clabernetesinternaltelemetry "github.com/clabernetes/clabernetes/internal/telemetry"
	"github.com/urfave/cli/v2"
)

// startHelperTelemetry starts the export of a process that runs in a device Pod and returns the
// flush to call at its end. It is best effort: a bad setting is reported and the process goes on.
func startHelperTelemetry(ctx context.Context, serviceName string) func() {
	telemetry, err := clabernetesinternaltelemetry.Start(ctx, serviceName, nil)
	if err != nil {
		clabernetesinternaltelemetry.Warnf(
			"%s: OTLP export is not complete: %v\n",
			serviceName,
			err,
		)
	}

	return telemetry.Shutdown
}

// tracedHelper runs a short helper action within one span and flushes before the process ends.
func tracedHelper(serviceName, span string, action cli.ActionFunc) cli.ActionFunc {
	return func(c *cli.Context) (err error) {
		ctx := c.Context
		if ctx == nil {
			ctx = context.Background()
		}

		defer startHelperTelemetry(ctx, serviceName)()

		ctx, running := clabernetesinternaltelemetry.StartSpan(ctx, span)
		defer func() { clabernetesinternaltelemetry.EndSpan(running, err) }()

		c.Context = ctx

		return action(c)
	}
}
