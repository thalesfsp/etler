package customapm

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thalesfsp/customerror/v2"
	"github.com/thalesfsp/etler/v5/internal/logging"
	"github.com/thalesfsp/etler/v5/internal/metrics"
	"github.com/thalesfsp/etler/v5/tracing"
	"github.com/thalesfsp/status"
	"github.com/thalesfsp/sypl/v2"
	"github.com/thalesfsp/sypl/v2/level"
	"github.com/thalesfsp/sypl/v2/output"
)

type recordedSpanData struct {
	EntityType string
	Name       string
	Operation  string
	Outcome    string
	Ended      bool
}

type recordedErrorData struct {
	Err error
}

type recordingSpan struct {
	tracer *recordingTracer
	idx    int
}

func (s *recordingSpan) End() {
	s.tracer.mu.Lock()
	defer s.tracer.mu.Unlock()

	s.tracer.spans[s.idx].Ended = true
}

type spanIndexCtxKey struct{}

type recordingTracer struct {
	mu     sync.Mutex
	spans  []recordedSpanData
	errors []recordedErrorData
}

func (r *recordingTracer) Start(
	ctx context.Context,
	entityType, name, operation string,
) (context.Context, tracing.Span) {
	r.mu.Lock()
	idx := len(r.spans)
	r.spans = append(r.spans, recordedSpanData{
		EntityType: entityType,
		Name:       name,
		Operation:  operation,
		Outcome:    string(Success),
	})
	r.mu.Unlock()

	return context.WithValue(ctx, spanIndexCtxKey{}, idx), &recordingSpan{tracer: r, idx: idx}
}

func (r *recordingTracer) RecordError(ctx context.Context, err error) {
	if err == nil {
		return
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	if idx, ok := ctx.Value(spanIndexCtxKey{}).(int); ok && idx >= 0 && idx < len(r.spans) {
		r.spans[idx].Outcome = string(Failure)
	}

	r.errors = append(r.errors, recordedErrorData{Err: err})
}

func (r *recordingTracer) LogFields(ctx context.Context) map[string]any {
	if _, ok := ctx.Value(spanIndexCtxKey{}).(int); !ok {
		return nil
	}

	return map[string]any{
		"trace.id":       "trace-001",
		"transaction.id": "tx-001",
		"span.id":        "span-001",
	}
}

func (r *recordingTracer) snapshotSpans() []recordedSpanData {
	r.mu.Lock()
	defer r.mu.Unlock()

	out := make([]recordedSpanData, len(r.spans))
	copy(out, r.spans)

	return out
}

func (r *recordingTracer) snapshotErrors() []recordedErrorData {
	r.mu.Lock()
	defer r.mu.Unlock()

	out := make([]recordedErrorData, len(r.errors))
	copy(out, r.errors)

	return out
}

func installRecordingTracer(t *testing.T) *recordingTracer {
	t.Helper()

	rt := &recordingTracer{}
	previous := tracing.Set(rt)

	t.Cleanup(func() {
		tracing.Set(previous)
	})

	return rt
}

// Trace starts and ends a span with the expected entityType, name, and operation.
func TestTrace_spanFieldsAndEnd(t *testing.T) {
	tests := []struct {
		name          string
		what          string
		nameOf        string
		operation     status.Status
		wantOperation string
	}{
		{
			name:          "running converter",
			what:          "converter",
			nameOf:        "normalize",
			operation:     status.Runnning,
			wantOperation: "running",
		},
		{
			name:          "done processor",
			what:          "processor",
			nameOf:        "sanitize",
			operation:     status.Done,
			wantOperation: "done",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rt := installRecordingTracer(t)

			ctx, ender := Trace(
				context.Background(),
				tt.what,
				tt.nameOf,
				tt.operation,
				nil,
				nil,
			)
			require.NotNil(t, ctx)

			spansBefore := rt.snapshotSpans()
			require.Len(t, spansBefore, 1)
			assert.False(t, spansBefore[0].Ended)
			assert.Equal(t, tt.what, spansBefore[0].EntityType)
			assert.Equal(t, tt.nameOf, spansBefore[0].Name)
			assert.Equal(t, tt.wantOperation, spansBefore[0].Operation)

			ender.End()

			spansAfter := rt.snapshotSpans()
			require.Len(t, spansAfter, 1)
			assert.True(t, spansAfter[0].Ended)
		})
	}
}

// Trace correlates debug logs with the active tracer's LogFields.
func TestTrace_logsCorrelationFromTracer(t *testing.T) {
	installRecordingTracer(t)

	recorder, recorderOutput := output.Recorder(level.Trace)
	l := sypl.New("customapm-test", recorderOutput)

	ctx, ender := Trace(
		context.Background(),
		"converter",
		"normalize",
		status.Runnning,
		l,
		nil,
	)
	require.NotNil(t, ctx)

	records := recorder.Messages()
	require.Len(t, records, 1)
	assert.Equal(t, level.Debug, records[0].Level)
	assert.Equal(t, "converter.normalize.running\n", records[0].OriginalContent)
	assert.Equal(t, "trace-001", records[0].Fields["trace.id"])
	assert.Equal(t, "tx-001", records[0].Fields["transaction.id"])
	assert.Equal(t, "span-001", records[0].Fields["span.id"])

	ender.End()
}

// Happy path: Trace increments the metric when provided and tolerates nil logger/metric.
func TestTrace_countsMetricAndToleratesNil(t *testing.T) {
	rt := installRecordingTracer(t)

	l := logging.Get().New("apm-test")
	metric := metrics.NewInt("etler.test.apm.running")

	ctx, ender := Trace(context.Background(), "test", "unit", status.Runnning, l, metric)
	require.NotNil(t, ctx)
	ender.End()

	assert.Equal(t, int64(1), metric.Value())
	assert.Len(t, rt.snapshotSpans(), 1)
}

// Bad path: TraceError returns the ORIGINAL (wrapped) error, increments the
// failure metric, and records the error on the installed tracer.
func TestTraceError_returnsOriginalAndCounts(t *testing.T) {
	rt := installRecordingTracer(t)

	l := logging.Get().New("apm-err-test")
	failed := metrics.NewInt("etler.test.apm.failed")

	inner := errors.New("inner-cause")
	wrapped := customerror.NewFailedToError("outer operation", customerror.WithError(inner))

	ctx, ender := Trace(context.Background(), "test", "unit-err", status.Runnning, l, nil)

	got := TraceError(ctx, wrapped, l, failed)
	ender.End()

	assert.Equal(t, wrapped, got, "the original error must be returned, not the unwrapped one")
	assert.Equal(t, int64(1), failed.Value())

	spans := rt.snapshotSpans()
	require.Len(t, spans, 1)
	assert.Equal(t, string(Failure), spans[0].Outcome)

	errs := rt.snapshotErrors()
	require.Len(t, errs, 1)
	assert.Equal(t, wrapped, errs[0].Err)
}

// Edge cases: nil error, nil metric, nil logger, and zero-value Ender.End.
func TestTraceError_edgeCases(t *testing.T) {
	rt := installRecordingTracer(t)

	err := TraceError(context.Background(), errors.New("plain"), nil, nil)
	assert.EqualError(t, err, "plain")
	assert.Len(t, rt.snapshotErrors(), 1)

	m := metrics.NewInt("etler.test.apm.nilerr")
	assert.NoError(t, TraceError(context.Background(), nil, nil, m))
	assert.Equal(t, int64(1), m.Value())
	assert.Len(t, rt.snapshotErrors(), 1)

	assert.NotPanics(t, func() {
		Ender{}.End()
	})
}

// Outcome constants stringify correctly.
func TestOutcome_String(t *testing.T) {
	assert.Equal(t, "failure", Failure.String())
	assert.Equal(t, "success", Success.String())
}

// Logger satisfies the logger contract and does not panic.
func TestNewLogger(t *testing.T) {
	l, err := NewLogger()
	require.NoError(t, err)
	require.NotNil(t, l)

	assert.NotPanics(t, func() {
		l.Errorf("error %d", 1)
		l.Debugf("debug %s", "x")
	})
}
