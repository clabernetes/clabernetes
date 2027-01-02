package telemetry

import (
	"context"
	"net/http"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	ctrlruntimereconcile "sigs.k8s.io/controller-runtime/pkg/reconcile"
)

const tracerName = "github.com/clabernetes/clabernetes"

// StartSpan starts a span of the process's tracer. Without tracing it does nothing.
//
//nolint:spancheck // the caller ends the span with EndSpan
func StartSpan(
	ctx context.Context,
	name string,
	attributes ...attribute.KeyValue,
) (context.Context, trace.Span) {
	return otel.Tracer(tracerName).Start(ctx, name, trace.WithAttributes(attributes...))
}

// EndSpan records err, if any, on span and ends it.
func EndSpan(span trace.Span, err error) {
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
	}

	span.End()
}

// RecordSpan makes a span for work that already happened, for loops where only some passes are
// worth one and that is known at their end.
//
//nolint:spancheck // EndSpan ends it
func RecordSpan(
	ctx context.Context,
	name string,
	start time.Time,
	err error,
	attributes ...attribute.KeyValue,
) {
	_, span := otel.Tracer(tracerName).Start(
		ctx,
		name,
		trace.WithTimestamp(start),
		trace.WithAttributes(attributes...),
	)
	EndSpan(span, err)
}

// Reconciler gives every reconcile of r its own trace.
func Reconciler(
	controller string,
	r ctrlruntimereconcile.Reconciler,
) ctrlruntimereconcile.Reconciler {
	return ctrlruntimereconcile.Func(
		func(ctx context.Context, req ctrlruntimereconcile.Request) (
			result ctrlruntimereconcile.Result,
			err error,
		) {
			ctx, span := StartSpan(
				ctx,
				"reconcile "+controller,
				attribute.String("c9s.controller", controller),
				attribute.String("k8s.namespace.name", req.Namespace),
				attribute.String("c9s.object.name", req.Name),
			)

			defer func() { EndSpan(span, err) }()

			return r.Reconcile(ctx, req)
		},
	)
}

// Transport traces the Kubernetes API requests that are made within a span. Requests outside one,
// such as watches and lease renewals, are not traced.
func Transport(next http.RoundTripper) http.RoundTripper {
	return otelhttp.NewTransport(
		next,
		otelhttp.WithFilter(func(r *http.Request) bool {
			return trace.SpanContextFromContext(r.Context()).IsValid() &&
				r.URL.Query().Get("watch") != "true"
		}),
	)
}
