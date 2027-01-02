package logging

import (
	"fmt"
	"io"
	"sync"

	clabernetesconstants "github.com/clabernetes/clabernetes/constants"
	clabernetesutil "github.com/clabernetes/clabernetes/util"
)

// Instance is a logging instance managed by the Manager.
type Instance interface { //nolint: interfacebloat
	Debug(f string)
	Debugf(f string, a ...any)
	Info(f string)
	Infof(f string, a ...any)
	Warn(f string)
	Warnf(f string, a ...any)
	Critical(f string)
	Criticalf(f string, a ...any)
	Fatal(f string)
	Fatalf(f string, a ...any)
	// Write implements io.Writer so that an instance can be used most places. Messages received
	// via Write will always have the current formatter applied, and all messages will be queued
	// for egress unless this logging instance's level is Disabled.
	Write(p []byte) (n int, err error)
	GetName() string
	GetLevel() string
}

type instance struct {
	lock      sync.Mutex
	name      string
	level     string
	formatter Formatter
	c         chan string
	done      chan any
	sink      func(Record)
}

func (i *instance) GetName() string {
	return i.name
}

func (i *instance) GetLevel() string {
	return i.level
}

// Debug accepts a Debug level log message with no formatting.
func (i *instance) Debug(f string) {
	i.lock.Lock()
	defer i.lock.Unlock()

	if !i.shouldLog(clabernetesconstants.Debug) {
		return
	}

	i.emit(clabernetesconstants.Debug, f)
}

// Debugf accepts a Debug level log message normal fmt.Sprintf type formatting.
func (i *instance) Debugf(f string, a ...any) {
	i.lock.Lock()
	defer i.lock.Unlock()

	if !i.shouldLog(clabernetesconstants.Debug) {
		return
	}

	i.emit(clabernetesconstants.Debug, fmt.Sprintf(f, a...))
}

// Info accepts an Info level log message with no formatting.
func (i *instance) Info(f string) {
	i.lock.Lock()
	defer i.lock.Unlock()

	if !i.shouldLog(clabernetesconstants.Info) {
		return
	}

	i.emit(clabernetesconstants.Info, f)
}

// Infof accepts an Info level log message normal fmt.Sprintf type formatting.
func (i *instance) Infof(f string, a ...any) {
	i.lock.Lock()
	defer i.lock.Unlock()

	if !i.shouldLog(clabernetesconstants.Info) {
		return
	}

	i.emit(clabernetesconstants.Info, fmt.Sprintf(f, a...))
}

// Warn accepts a Warn level log message with no formatting.
func (i *instance) Warn(f string) {
	i.lock.Lock()
	defer i.lock.Unlock()

	if !i.shouldLog(clabernetesconstants.Warn) {
		return
	}

	i.emit(clabernetesconstants.Warn, f)
}

// Warnf accepts a Warn level log message normal fmt.Sprintf type formatting.
func (i *instance) Warnf(f string, a ...any) {
	i.lock.Lock()
	defer i.lock.Unlock()

	if !i.shouldLog(clabernetesconstants.Warn) {
		return
	}

	i.emit(clabernetesconstants.Warn, fmt.Sprintf(f, a...))
}

// Critical accepts a Critical level log message with no formatting.
func (i *instance) Critical(f string) {
	i.lock.Lock()
	defer i.lock.Unlock()

	if !i.shouldLog(clabernetesconstants.Critical) {
		return
	}

	i.emit(clabernetesconstants.Critical, f)
}

// Criticalf accepts a Critical level log message normal fmt.Sprintf type formatting.
func (i *instance) Criticalf(f string, a ...any) {
	i.lock.Lock()
	defer i.lock.Unlock()

	if !i.shouldLog(clabernetesconstants.Critical) {
		return
	}

	i.emit(clabernetesconstants.Critical, fmt.Sprintf(f, a...))
}

// Fatal accepts a Fatal level log message with no formatting. After emitting the message the log
// manager is flushed and the program is crashed via the calbernetesutil.Panic function.
func (i *instance) Fatal(f string) {
	i.lock.Lock()
	defer i.lock.Unlock()

	msg := f

	i.record(clabernetesconstants.Fatal, msg)

	formattedMsg := i.formatter(i, clabernetesconstants.Fatal, msg)

	i.enqueue(formattedMsg)

	GetManager().Flush()

	clabernetesutil.Panic(formattedMsg)
}

// Fatalf accepts a Fatal level log message normal fmt.Sprintf type formatting. After emitting the
// message the log manager is flushed and the program is crashed via the calbernetesutil.Panic
// function.
func (i *instance) Fatalf(f string, a ...any) {
	i.lock.Lock()
	defer i.lock.Unlock()

	msg := fmt.Sprintf(f, a...)

	i.record(clabernetesconstants.Fatal, msg)

	formattedMsg := i.formatter(i, clabernetesconstants.Fatal, msg)

	i.enqueue(formattedMsg)

	GetManager().Flush()

	clabernetesutil.Panic(formattedMsg)
}

// Write allows a logging instance to be used as an io.Writer. Messages received via this method
// will always be logged at informational unless the logger level is Disabled.
func (i *instance) Write(p []byte) (n int, err error) {
	return i.write(p, true)
}

func (i *instance) write(p []byte, record bool) (int, error) {
	i.lock.Lock()
	defer i.lock.Unlock()

	if i.level == clabernetesconstants.Disabled {
		return 0, nil
	}

	if record {
		i.record(parseWritten(string(p)))
	}

	i.enqueue(i.formatter(i, clabernetesconstants.Info, string(p)))

	return len(p), nil
}

func (i *instance) emit(level, msg string) {
	i.record(level, msg)
	i.enqueue(i.formatter(i, level, msg))
}

func (i *instance) record(level, msg string) {
	if i.sink != nil {
		i.sink(Record{Logger: i.name, Level: level, Message: msg})
	}
}

func (i *instance) enqueue(m string) {
	i.c <- m
}

func (i *instance) shouldLog(l string) bool {
	switch i.level {
	case clabernetesconstants.Disabled:
		return false
	case clabernetesconstants.Debug:
		return true
	case clabernetesconstants.Info:
		switch l {
		case clabernetesconstants.Info, clabernetesconstants.Warn, clabernetesconstants.Critical:
			return true
		default:
			return false
		}
	case clabernetesconstants.Warn:
		switch l {
		case clabernetesconstants.Warn, clabernetesconstants.Critical:
			return true
		default:
			return false
		}
	case clabernetesconstants.Critical:
		if l == clabernetesconstants.Critical {
			return true
		}
	}

	return false
}

// Unrecorded returns a writer that logs like i.Write but hands nothing to the record sink. It is
// for a source that writes a message more than once, as klog does for warnings and errors.
func Unrecorded(i Instance) io.Writer {
	if concrete, ok := i.(*instance); ok {
		return unrecorded{concrete}
	}

	return i
}

type unrecorded struct{ i *instance }

func (u unrecorded) Write(p []byte) (int, error) {
	return u.i.write(p, false)
}
