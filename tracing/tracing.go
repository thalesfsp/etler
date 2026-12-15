// Package tracing is the hook etler calls around pipeline, stage, processor,
// converter, and loader executions.
//
// By default it does nothing: etler links no tracing backend and starts nothing
// at init. To send etler's spans somewhere, install a Tracer once at start-up,
// before the first pipeline run:
//
//	tracing.Set(myTracer)
//
// The Elastic APM implementation lives in the opt-in package
// github.com/thalesfsp/etler/elasticapm/v5; only programs that import it link
// Elastic APM.
package tracing

import (
	"context"
	"sync/atomic"
)

//////
// Vars, consts, and types.
//////

// Span is an execution's span. End is called exactly once, when the execution
// returns.
type Span interface {
	End()
}

// Tracer receives etler's execution telemetry. Implementations must be safe for
// concurrent use.
type Tracer interface {
	// Start starts a span for one execution and returns the context the
	// execution runs in. entityType is the component kind ("pipeline", "stage",
	// "processor", "converter", "loader"), name the component name, and
	// operation the lifecycle status (e.g., "running").
	Start(ctx context.Context, entityType, name, operation string) (context.Context, Span)

	// RecordError reports a failed execution. err is never nil when called by
	// etler.
	RecordError(ctx context.Context, err error)

	// LogFields returns the fields that correlate a log line with the trace in
	// ctx, such as a trace id. It may return nil.
	LogFields(ctx context.Context) map[string]any
}

// holder lets atomic.Pointer store an interface value.
type holder struct{ tracer Tracer }

type noopSpan struct{}

func (noopSpan) End() {}

type noopTracer struct{}

func (noopTracer) Start(ctx context.Context, _, _, _ string) (context.Context, Span) {
	return ctx, noopSpan{}
}

func (noopTracer) RecordError(context.Context, error) {}

func (noopTracer) LogFields(context.Context) map[string]any { return nil }

var current atomic.Pointer[holder]

//////
// Exported functionalities.
//////

// Noop returns the default Tracer, which does nothing.
func Noop() Tracer {
	return noopTracer{}
}

// Get returns the installed Tracer, or the no-op one when none is installed.
func Get() Tracer {
	if h := current.Load(); h != nil {
		return h.tracer
	}

	return noopTracer{}
}

// Set installs t as the Tracer for every etler operation and returns the one it
// replaces. Set(nil) restores the no-op Tracer.
func Set(t Tracer) Tracer {
	if t == nil {
		t = noopTracer{}
	}

	previous := current.Swap(&holder{tracer: t})
	if previous == nil {
		return noopTracer{}
	}

	return previous.tracer
}

// Start starts a span on the installed Tracer. It never returns a nil Span.
func Start(ctx context.Context, entityType, name, operation string) (context.Context, Span) {
	ctx, span := Get().Start(ctx, entityType, name, operation)
	if span == nil {
		span = noopSpan{}
	}

	return ctx, span
}
