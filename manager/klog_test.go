package manager_test

import (
	"testing"
	"time"

	claberneteslogging "github.com/clabernetes/clabernetes/logging"
	clabernetesmanager "github.com/clabernetes/clabernetes/manager"
	"k8s.io/klog/v2"
)

// TestKlogMessagesAreRecordedOnce goes through klog itself, which writes an error to the ERROR,
// WARNING and INFO outputs. Both the global logging Manager and klog's setup happen once per test
// binary.
func TestKlogMessagesAreRecordedOnce(t *testing.T) {
	var records []claberneteslogging.Record

	// the loggers run on the goroutines of the logging Manager, hence a channel
	printed := make(chan struct{}, 16)

	claberneteslogging.InitManager(
		claberneteslogging.WithLogger(func(...any) { printed <- struct{}{} }),
		claberneteslogging.WithRecordSink(
			func(r claberneteslogging.Record) { records = append(records, r) },
			nil,
		),
	)

	err := clabernetesmanager.CreateNewKlogLogger(claberneteslogging.GetManager())
	if err != nil {
		t.Fatal(err)
	}

	klog.Error("broken")
	klog.Warning("careful")
	klog.Info("fine")
	klog.Flush()
	claberneteslogging.GetManager().Flush()

	levels := make([]string, 0, len(records))
	for _, r := range records {
		levels = append(levels, r.Level)
	}

	if len(records) != 3 || levels[0] != "critical" || levels[1] != "warn" || levels[2] != "info" {
		t.Fatalf("got records %+v", records)
	}

	// stdout keeps what klog writes: three lines for the error, two for the warning, one for info
	for got := range 6 {
		select {
		case <-printed:
		case <-time.After(5 * time.Second):
			t.Fatalf("printed %d lines, want 6", got)
		}
	}
}
