package logging_test

import (
	"slices"
	"testing"

	claberneteslogging "github.com/clabernetes/clabernetes/logging"
)

// TestRecordsOfWrittenLines goes through the global Manager, which can be initialised once per
// test binary, so it is the only test of this package that does.
func TestRecordsOfWrittenLines(t *testing.T) {
	var got []claberneteslogging.Record

	claberneteslogging.InitManager(
		claberneteslogging.WithLogger(func(...any) {}),
		claberneteslogging.WithRecordSink(
			func(r claberneteslogging.Record) { got = append(got, r) },
			nil,
		),
	)

	logger := claberneteslogging.GetManager().MustRegisterAndGetLogger("written", "info")

	// the formatter of a plain instance leaves klog lines alone, as the sink must not
	for _, line := range []string{
		"E0101 22:16:39.753329       1 controller.go:369] \"failed\"\n",
		"W1231 00:00:00.000001 12 a.go:1] careful",
		"Error 1234 happened\n",
	} {
		_, err := logger.Write([]byte(line))
		if err != nil {
			t.Fatal(err)
		}
	}

	claberneteslogging.GetManager().Flush()

	want := []claberneteslogging.Record{
		{Logger: "written", Level: "critical", Message: "controller.go:369] \"failed\""},
		{Logger: "written", Level: "warn", Message: "a.go:1] careful"},
		{Logger: "written", Level: "info", Message: "Error 1234 happened"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}
