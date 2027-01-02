package telemetry

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	otellog "go.opentelemetry.io/otel/log"
	logglobal "go.opentelemetry.io/otel/log/global"
)

// Infof writes the line to stderr and, when logs are exported, sends it as a record. It is for the
// helper processes, which log to stderr rather than through the logging Manager.
func Infof(format string, a ...any) {
	stderrf(otellog.SeverityInfo, format, a...)
}

// Warnf is Infof for something that went wrong.
func Warnf(format string, a ...any) {
	stderrf(otellog.SeverityWarn, format, a...)
}

func stderrf(severity otellog.Severity, format string, a ...any) {
	line := fmt.Sprintf(format, a...)

	_, _ = fmt.Fprint(os.Stderr, line)

	record := otellog.Record{}
	record.SetTimestamp(time.Now())
	record.SetSeverity(severity)
	record.SetSeverityText(severity.String())
	record.SetBody(attribute.StringValue(strings.TrimRight(line, "\n")))

	logglobal.GetLoggerProvider().Logger(scopeName).Emit(context.Background(), record)
}
