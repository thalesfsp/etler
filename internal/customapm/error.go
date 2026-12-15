package customapm

import (
	"context"
	"errors"
	"expvar"
	"sync"

	"github.com/thalesfsp/etler/v5/internal/logging"
	"github.com/thalesfsp/etler/v5/tracing"
	"github.com/thalesfsp/sypl/v2"
	"github.com/thalesfsp/sypl/v2/fields"
	"github.com/thalesfsp/sypl/v2/level"
)

// Outcome represents a span outcome.
type Outcome string

const (
	// Failure is the outcome when the span failed.
	Failure Outcome = "failure"

	// Success is the outcome when the span succeeded.
	Success Outcome = "success"
)

type (
	errorSanitizerCtxKey struct{}
	traceDedupCtxKey     struct{}
)

type traceDedup struct {
	mu   sync.Mutex
	seen []error
}

// String returns the outcome value.
func (o Outcome) String() string {
	return string(o)
}

// ContextWithErrorSanitizer returns a copy of ctx carrying fn to sanitize
// errors before logging and trace capture.
func ContextWithErrorSanitizer(ctx context.Context, fn func(error) error) context.Context {
	return context.WithValue(ctx, errorSanitizerCtxKey{}, fn)
}

// ErrorSanitizerFromCtx returns the error sanitizer carried by ctx, or nil when absent.
func ErrorSanitizerFromCtx(ctx context.Context) func(error) error {
	if ctx == nil {
		return nil
	}

	fn, _ := ctx.Value(errorSanitizerCtxKey{}).(func(error) error)

	return fn
}

func ensureTraceDedup(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}

	if _, ok := ctx.Value(traceDedupCtxKey{}).(*traceDedup); ok {
		return ctx
	}

	return context.WithValue(ctx, traceDedupCtxKey{}, &traceDedup{})
}

// TraceError increments metric when non-nil, records and logs err via the
// installed tracing.Tracer (applying any context error sanitizer and
// suppressing duplicate logging/capture for already-seen error causes), and
// returns the original err.
func TraceError(
	ctx context.Context,
	err error,
	l sypl.ISypl,
	metric *expvar.Int,
) error {
	//////
	// Metric.
	//////

	if metric != nil {
		metric.Add(1)
	}

	if err == nil {
		return nil
	}

	originalError := err

	if ctx != nil {
		if dedup, _ := ctx.Value(traceDedupCtxKey{}).(*traceDedup); dedup != nil {
			dedup.mu.Lock()
			for _, seenErr := range dedup.seen {
				if errors.Is(err, seenErr) {
					dedup.mu.Unlock()

					return originalError
				}
			}

			dedup.seen = append(dedup.seen, err)
			dedup.mu.Unlock()
		}
	}

	capturedErr := originalError
	if sanitizer := ErrorSanitizerFromCtx(ctx); sanitizer != nil {
		capturedErr = sanitizer(originalError)
	}

	if capturedErr != nil {
		tracing.Get().RecordError(ctx, capturedErr)

		//////
		// Logging
		//////

		// Correlates the trace, span and log, and logs it.
		if l != nil {
			l.PrintlnWithOptions(
				level.Error,
				capturedErr.Error(),
				sypl.WithFields(logging.ToAPM(ctx, make(fields.Fields))),
			)
		}
	}

	return originalError
}
