package customapm

import (
	"context"
	"expvar"

	"github.com/thalesfsp/etler/v5/internal/logging"
	"github.com/thalesfsp/etler/v5/tracing"
	"github.com/thalesfsp/status"
	"github.com/thalesfsp/sypl/v2"
	"github.com/thalesfsp/sypl/v2/fields"
	"github.com/thalesfsp/sypl/v2/level"
)

//////
// Vars, consts, and types.
//////

// Ender owns a traced span.
type Ender struct {
	span tracing.Span
}

//////
// Methods.
//////

// End ends the span owned by this ender.
func (e Ender) End() {
	if e.span != nil {
		e.span.End()
	}
}

// logAndMetrics logs and metrics.
func logAndMetrics(
	ctx context.Context,
	what, nameOf string,
	operation status.Status,
	l sypl.ISypl,
	metric *expvar.Int,
) {
	//////
	// Metrics.
	//////

	if metric != nil {
		metric.Add(1)
	}

	//////
	// Logging
	//////

	// Correlates the trace, span and log, and logs it.
	if logging.Admits(l, level.Debug) {
		message := what + "." + nameOf + "." + operation.String()

		l.PrintlnWithOptions(
			level.Debug,
			message,
			sypl.WithFields(logging.ToAPM(ctx, make(fields.Fields))),
		)
	}
}

// Trace starts a span on the installed tracing.Tracer (a no-op unless the
// application installed one, e.g. with elasticapm.Enable). It returns the
// tracing context and an Ender that the caller must end. metric is incremented
// when non-nil.
func Trace(
	ctx context.Context,
	what, nameOf string,
	operation status.Status,
	l sypl.ISypl,
	metric *expvar.Int,
) (context.Context, Ender) {
	ctx = ensureTraceDedup(ctx)

	ctx, span := tracing.Start(ctx, what, nameOf, operation.String())

	logAndMetrics(ctx, what, nameOf, operation, l, metric)

	return ctx, Ender{span: span}
}
