package logging

import (
	"regexp"
	"strings"

	clabernetesconstants "github.com/clabernetes/clabernetes/constants"
)

// klogHeader matches the severity, date, time and process id that klog puts before a message.
var klogHeader = regexp.MustCompile(
	`^([IWEF])\d{4} \d{2}:\d{2}:\d{2}\.\d+ +\d+ `,
)

// parseWritten splits a line that arrived through Write into its level and message. A klog line
// loses its header, which only repeats the severity and time of the Record. Anything else is
// informational and unchanged.
func parseWritten(line string) (level, message string) {
	line = strings.TrimRight(line, "\n")

	header := klogHeader.FindStringSubmatch(line)
	if header == nil {
		return clabernetesconstants.Info, line
	}

	switch header[1] {
	case "W":
		level = clabernetesconstants.Warn
	case "E":
		level = clabernetesconstants.Critical
	case "F":
		level = clabernetesconstants.Fatal
	default:
		level = clabernetesconstants.Info
	}

	return level, line[len(header[0]):]
}
