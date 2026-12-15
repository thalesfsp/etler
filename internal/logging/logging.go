package logging

import (
	"context"
	"maps"
	"os"
	"reflect"
	"sync"

	"github.com/thalesfsp/etler/v5/tracing"
	"github.com/thalesfsp/sypl/v2"
	"github.com/thalesfsp/sypl/v2/fields"
	"github.com/thalesfsp/sypl/v2/level"
	"github.com/thalesfsp/sypl/v2/processor"
	"github.com/thalesfsp/sypl/v2/shared"
	"github.com/thalesfsp/sypl/v2/status"
)

//////
// Vars, consts, and types.
//////

// Singleton.
var (
	once            sync.Once
	singletonLogger *Logger
)

// Logger is the application's shared sypl logger.
type Logger struct {
	// Sypl provides the underlying logging implementation.
	*sypl.Sypl
}

//////
// Exported functionalities.
//////

// Admits reports whether a log call at `lvl` can actually reach an output, so
// callers can skip building a payload that would be discarded.
//
// It mirrors sypl's own fast-gate rule (`(*Sypl).fastGated`) for output levels
// and runtime overrides:
//
//   - `SYPL_LEVEL` and `SYPL_FILTER` raise levels and filter by component at
//     runtime, so when either is set this defers to sypl and admits everything.
//   - `Fatal` always runs the full pipeline — it exits the process.
//   - Otherwise a call is admitted when any ENABLED output's max level covers
//     it. Levels are read live, so reconfiguration is observed immediately.
//
// Output processors run before sypl's output-level check and may force a
// message. IProcessor exposes no capability metadata to distinguish those
// processors; treating every processor as force-capable would disable this gate
// because etler attaches ChangeFirstCharCase to every output.
func Admits(l sypl.ISypl, lvl level.Level) bool {
	if isNilLogger(l) || lvl == level.None {
		return false
	}

	// Both env vars can raise the effective level at runtime. sypl honours them
	// on its slow path only, so gating here would silently defeat them unless
	// the logger explicitly opted into ignoring env overrides.
	if s, ok := l.(interface{ FastGateIgnoreEnv() bool }); !ok || !s.FastGateIgnoreEnv() {
		if os.Getenv(shared.LevelEnvVar) != "" || os.Getenv(shared.FilterEnvVar) != "" {
			return true
		}
	}

	if lvl == level.Fatal {
		return true
	}

	for _, o := range l.GetOutputs() {
		if o.GetStatus() == status.Enabled && lvl <= o.GetMaxLevel() {
			return true
		}
	}

	return false
}

// NewSilentLogger returns a silent sypl logger with no outputs, fast-gating
// enabled, and runtime env overrides ignored, eliminating per-call os.Getenv
// locks and stderr output on hot paths.
func NewSilentLogger(name string) *sypl.Sypl {
	return sypl.New(name).
		SetFastGate(true).
		SetFastGateIgnoreEnv(true)
}

// isNilLogger detects both nil interfaces and interfaces holding nil values.
func isNilLogger(l sypl.ISypl) bool {
	if l == nil {
		return true
	}

	value := reflect.ValueOf(l)

	switch value.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return value.IsNil()
	default:
		return false
	}
}

// Get returns the process-wide logger, initializing it with Error as its
// default maximum level on the first call.
//
// Non-error messages admitted by the configured maximum level go to standard
// output; Fatal and Error messages go to standard error.
//
// NOTE: Use `SYPL_LEVEL` env var to overwrite the max level.
func Get() *Logger {
	once.Do(func() {
		// Setup logger with default sane values. Default outputs: stdout, and
		// stderr.
		l := sypl.NewDefault("etler", level.Error).SetFastGate(true)

		//////
		// Default outputs' processors.
		//////

		// Add secret redaction and lower case processors to all outputs.
		for _, o := range l.GetOutputs() {
			o.AddProcessors(
				processor.Redact(),
				processor.ChangeFirstCharCase(processor.Lowercase),
			)
		}

		//////
		// Set singleton.
		//////

		singletonLogger = &Logger{l}

		//////
		// Notify end of logger setup.
		//////

		l.Debuglnf("global logger setup, outputs: %s", l.GetOutputs())
	})

	return singletonLogger
}

// ToAPM adds the installed tracing.Tracer's log-correlation fields (e.g.
// `trace.id`) to f. It allocates f when nil and leaves it unchanged when the
// tracer returns nil.
func ToAPM(ctx context.Context, f fields.Fields) fields.Fields {
	if f == nil {
		f = fields.Fields{}
	}

	maps.Copy(f, tracing.Get().LogFields(ctx))

	return f
}
