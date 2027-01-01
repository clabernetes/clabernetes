package logging

// Record is one log message before a Formatter is applied to it.
type Record struct {
	// Logger is the name of the logging instance that emitted the message.
	Logger string
	// Level is one of the clabernetes log level constants.
	Level string
	// Message is the unformatted message.
	Message string
}
