//go:build linux

package directruntime

import (
	"context"

	clabernetesinternaltelemetry "github.com/clabernetes/clabernetes/internal/telemetry"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// observeCounters exports the per-link wire counters. Without metric export the global meter does
// nothing and the callback is never run. The returned function stops the observation.
func (w *fabricWire) observeCounters() func() {
	meter := otel.Meter("github.com/clabernetes/clabernetes/wire")

	frames, framesErr := meter.Int64ObservableCounter(
		"c9s.wire.frames",
		metric.WithDescription("frames carried by a fabric wire link"),
	)
	dropped, droppedErr := meter.Int64ObservableCounter(
		"c9s.wire.dropped_frames",
		metric.WithDescription("frames a fabric wire link dropped, by cause"),
	)

	if framesErr != nil || droppedErr != nil {
		clabernetesinternaltelemetry.Warnf("connectivity: wire metrics are off\n")

		return func() {}
	}

	registration, err := meter.RegisterCallback(
		func(_ context.Context, observer metric.Observer) error {
			w.mu.Lock()
			defer w.mu.Unlock()

			for _, link := range w.links {
				observeLink(observer, frames, dropped, link.linkID, link.counters)
			}

			return nil
		},
		frames,
		dropped,
	)
	if err != nil {
		clabernetesinternaltelemetry.Warnf("connectivity: wire metrics are off: %v\n", err)

		return func() {}
	}

	return func() { _ = registration.Unregister() }
}

func observeLink(
	observer metric.Observer,
	frames, dropped metric.Int64ObservableCounter,
	linkID uint32,
	counters fabricWireLinkCounters,
) {
	id := attribute.Int64("c9s.link.id", int64(linkID))
	observe := func(instrument metric.Int64Observable, value uint64, kind attribute.KeyValue) {
		observer.ObserveInt64(
			instrument,
			int64(value), //nolint:gosec // a frame count does not reach 2^63.
			metric.WithAttributes(id, kind),
		)
	}

	observe(frames, counters.txFrames, attribute.String("direction", "transmit"))
	observe(frames, counters.rxFrames, attribute.String("direction", "receive"))

	for cause, value := range map[string]uint64{
		"expiry":           counters.dropExpiry,
		"memory-cap":       counters.dropMemoryCap,
		"geometry":         counters.dropGeometry,
		"oversize":         counters.dropOversize,
		"stale-generation": counters.dropStaleGeneration,
		"foreign-source":   counters.dropForeignSource,
		"unresolved-peer":  counters.dropUnresolvedPeer,
		"send-full":        counters.dropSendFull,
		"inject":           counters.dropInject,
		"capture-queue":    counters.dropCaptureLost,
	} {
		observe(dropped, value, attribute.String("cause", cause))
	}
}
