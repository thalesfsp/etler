package elasticapm_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thalesfsp/customerror/v2"
	"github.com/thalesfsp/etler/elasticapm/v5"
	"github.com/thalesfsp/etler/v5/converter"
	"github.com/thalesfsp/etler/v5/converters/passthru"
	"github.com/thalesfsp/etler/v5/pipeline"
	"github.com/thalesfsp/etler/v5/processor"
	"github.com/thalesfsp/etler/v5/stage"
	"github.com/thalesfsp/etler/v5/tracing"
	"go.elastic.co/apm"
	"go.elastic.co/apm/apmtest"
)

func recording(t *testing.T) *apmtest.RecordingTracer {
	t.Helper()

	tracer := apmtest.NewRecordingTracer()
	previous := tracing.Set(elasticapm.New(tracer.Tracer))

	t.Cleanup(func() {
		tracing.Set(previous)
		tracer.Close()
	})

	return tracer
}

// Opt-in path, end to end: installing the Elastic tracer records transactions,
// spans, and failures across an etler pipeline run.
func TestOptIn_EndToEndThroughPipeline(t *testing.T) {
	tracer := recording(t)
	ctx := t.Context()

	double, err := processor.New(
		"apm-double",
		"doubles values",
		func(_ context.Context, in []int) ([]int, error) {
			out := make([]int, len(in))
			for i, v := range in {
				out[i] = v * 2
			}

			return out, nil
		},
	)
	require.NoError(t, err)

	conv, err := passthru.New[int]()
	require.NoError(t, err)

	stg, err := stage.New("apm-stage", "stage", conv, double)
	require.NoError(t, err)

	p, err := pipeline.New("apm-pipe", "pipeline", false, stg)
	require.NoError(t, err)

	out, err := p.Run(ctx, []int{1, 2})
	require.NoError(t, err)
	require.Len(t, out, 1)
	assert.Equal(t, []int{2, 4}, out[0].ConvertedData)

	tracer.Flush(nil)
	payloads := tracer.Payloads()

	require.Len(t, payloads.Transactions, 1, "pipeline starts one transaction reused by children")
	assert.Equal(t, "apm-pipe", payloads.Transactions[0].Name)
	assert.Equal(t, "pipeline", payloads.Transactions[0].Type)
	assert.GreaterOrEqual(t, len(payloads.Spans), 4)

	// Failing converter records the error and marks the span failed.
	failConv, err := converter.New(
		"apm-fail-conv",
		"fails",
		func(context.Context, int) (int, error) {
			return 0, customerror.NewFailedToError("convert", customerror.WithError(errors.New("boom")))
		},
	)
	require.NoError(t, err)

	_, err = failConv.Run(ctx, 1)
	require.Error(t, err)

	tracer.Flush(nil)
	payloads = tracer.Payloads()
	assert.NotEmpty(t, payloads.Errors)
}

// Enable installs Elastic APM on apm.DefaultTracer and returns the tracer it
// replaced.
func TestEnable_UsesDefaultTracer(t *testing.T) {
	tracer := apmtest.NewRecordingTracer()
	defer tracer.Close()

	prevDefault := apm.DefaultTracer
	apm.DefaultTracer = tracer.Tracer

	defer func() { apm.DefaultTracer = prevDefault }()

	previous := elasticapm.Enable()
	defer tracing.Set(previous)

	assert.Equal(t, tracing.Noop(), previous)
	assert.IsType(t, &elasticapm.Tracer{}, tracing.Get())

	_, span := tracing.Start(t.Context(), "converter", "normalize", "running")
	span.End()

	tracer.Flush(nil)
	spans := tracer.Payloads().Spans
	require.Len(t, spans, 1)
	assert.Equal(t, "normalize.running", spans[0].Name)
	assert.Equal(t, "converter", spans[0].Type)
	assert.Equal(t, "normalize", spans[0].Subtype)
	assert.Equal(t, "running", spans[0].Action)
	assert.Len(t, tracer.Payloads().Transactions, 1)
}

// An inbound transaction is reused and NOT ended — the caller owns it.
func TestStart_ExistingTransactionNotEnded(t *testing.T) {
	tracer := apmtest.NewRecordingTracer()
	defer tracer.Close()

	tx := tracer.StartTransaction("parent", "request")
	ctx := apm.ContextWithTransaction(t.Context(), tx)

	ctx, span := elasticapm.New(tracer.Tracer).Start(ctx, "converter", "normalize", "running")
	require.NotNil(t, span)
	assert.Same(t, tx, apm.TransactionFromContext(ctx))

	span.End()
	tracer.Flush(nil)

	payloads := tracer.Payloads()
	assert.Empty(t, payloads.Transactions, "the caller-owned transaction must not be ended")
	assert.Len(t, payloads.Spans, 1)

	tx.End()
}

// RecordError marks the span failed and preserves wrapped customerror context;
// nil is ignored.
func TestRecordError(t *testing.T) {
	tracer := apmtest.NewRecordingTracer()
	defer tracer.Close()

	et := elasticapm.New(tracer.Tracer)
	ctx, span := et.Start(t.Context(), "processor", "sanitize", "running")

	et.RecordError(ctx, nil)

	wrapped := customerror.NewFailedToError(
		"process",
		customerror.WithError(assert.AnError),
		customerror.WithField("processor", "sanitize"),
	)
	et.RecordError(ctx, wrapped)

	assert.Equal(t, "failure", apm.SpanFromContext(ctx).Outcome)

	span.End()
	tracer.Flush(nil)

	errs := tracer.Payloads().Errors
	require.Len(t, errs, 1)
	assert.Contains(t, errs[0].Exception.Message, "processor=sanitize")
	assert.Contains(t, errs[0].Exception.Message, assert.AnError.Error())
}

// LogFields carries the trace, transaction and span ids, or nil with no
// transaction.
func TestLogFields(t *testing.T) {
	tracer := apmtest.NewRecordingTracer()
	defer tracer.Close()

	et := elasticapm.New(tracer.Tracer)
	assert.Nil(t, et.LogFields(t.Context()))

	tx := tracer.StartTransaction("tx", "test")
	defer tx.End()

	ctx := apm.ContextWithTransaction(t.Context(), tx)

	f := et.LogFields(ctx)
	assert.Equal(t, tx.TraceContext().Trace.String(), f["trace.id"])
	assert.Equal(t, tx.TraceContext().Span.String(), f["transaction.id"])
	assert.NotContains(t, f, "span.id")

	span, ctx := apm.StartSpan(ctx, "span", "test")
	defer span.End()

	assert.Equal(t, span.TraceContext().Span.String(), et.LogFields(ctx)["span.id"])
}
