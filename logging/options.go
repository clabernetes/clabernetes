package logging

// Option is a functional option type for applying options to the logging Manager.
type Option func(m *manager)

// WithLogger appends a logger (a function that accepts an interface) to the logging Manager's set
// of loggers.
func WithLogger(logger func(...any)) Option {
	return func(m *manager) {
		m.loggers = append(m.loggers, logger)
	}
}

// WithRecordSink hands every Record that is logged to sink, besides the formatted message that
// goes to the loggers. sink is called on the logging goroutine of the caller and must not block or
// log through this Manager. flush, if not nil, is called at the end of Manager.Flush.
func WithRecordSink(sink func(Record), flush func()) Option {
	return func(m *manager) {
		m.sink = sink
		m.sinkFlush = flush
	}
}
