package customapm

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thalesfsp/customerror/v2"
	"github.com/thalesfsp/etler/v5/internal/metrics"
	"github.com/thalesfsp/status"
	"github.com/thalesfsp/sypl/v2"
	"github.com/thalesfsp/sypl/v2/level"
	"github.com/thalesfsp/sypl/v2/output"
)

func TestTraceError_preservesWrappedContextAndDeduplicates(t *testing.T) {
	rt := installRecordingTracer(t)
	logRecorder, logOut := output.Recorder(level.Trace)
	l := sypl.New("customapm-hardening", logOut)

	inner := errors.New("root-cause")
	procErr := customerror.NewFailedToError("process", customerror.WithError(inner), customerror.WithField("processor", "p1"))
	stageErr := customerror.NewFailedToError("run stage", customerror.WithError(procErr), customerror.WithField("stage", "s1"))

	ctx, ender := Trace(context.Background(), "pipeline", "pipe1", status.Runnning, l, nil)

	m1 := metrics.NewInt("etler.test.dedup.1")
	m2 := metrics.NewInt("etler.test.dedup.2")

	got1 := TraceError(ctx, procErr, l, m1)
	assert.Equal(t, procErr, got1)

	got2 := TraceError(ctx, stageErr, l, m2)
	assert.Equal(t, stageErr, got2)

	ender.End()

	assert.Equal(t, int64(1), m1.Value())
	assert.Equal(t, int64(1), m2.Value())

	spans := rt.snapshotSpans()
	require.Len(t, spans, 1)
	assert.Equal(t, string(Failure), spans[0].Outcome)

	// Only the first error is logged/captured; stageErr wrapping procErr is deduplicated.
	var errorMessages []string
	for _, msg := range logRecorder.Messages() {
		if msg.Level == level.Error {
			errorMessages = append(errorMessages, msg.OriginalContent)
		}
	}
	require.Len(t, errorMessages, 1)
	assert.Contains(t, errorMessages[0], "failed to process")
	assert.Contains(t, errorMessages[0], "processor=p1")
	assert.Contains(t, errorMessages[0], "root-cause")

	errs := rt.snapshotErrors()
	require.Len(t, errs, 1)
	assert.Contains(t, errs[0].Err.Error(), "processor=p1")

	// Negative control: an unrelated error in the same trace IS logged and captured.
	otherErr := errors.New("distinct-cause")
	m3 := metrics.NewInt("etler.test.dedup.3")
	ctx2, ender2 := Trace(ctx, "stage", "s2", status.Runnning, l, nil)
	got3 := TraceError(ctx2, otherErr, l, m3)
	assert.Equal(t, otherErr, got3)
	ender2.End()

	assert.Equal(t, int64(1), m3.Value())
	require.Len(t, rt.snapshotErrors(), 2)
}

func TestTraceError_sanitizerRedactsLogAndTraceButReturnsOriginal(t *testing.T) {
	rt := installRecordingTracer(t)
	logRecorder, logOut := output.Recorder(level.Trace)
	l := sypl.New("customapm-sanitizer", logOut)

	secret := errors.New("bearer-secret-token")
	wrapped := customerror.NewFailedToError("process", customerror.WithError(secret))

	ctx := ContextWithErrorSanitizer(context.Background(), func(err error) error {
		return errors.New("redacted-error")
	})
	ctx, ender := Trace(ctx, "pipeline", "pipe-sanitized", status.Runnning, l, nil)

	got := TraceError(ctx, wrapped, l, nil)
	ender.End()

	// Caller receives the original error.
	assert.Equal(t, wrapped, got)
	require.ErrorIs(t, got, secret)

	// Logs and trace capture see only the sanitized error.
	for _, msg := range logRecorder.Messages() {
		if msg.Level == level.Error {
			assert.Contains(t, msg.OriginalContent, "redacted-error")
			assert.NotContains(t, msg.OriginalContent, "bearer-secret-token")
		}
	}

	errs := rt.snapshotErrors()
	require.Len(t, errs, 1)
	assert.Contains(t, errs[0].Err.Error(), "redacted-error")
	assert.NotContains(t, errs[0].Err.Error(), "bearer-secret-token")
}

func TestErrorSanitizerFromCtx_edgeCases(t *testing.T) {
	var nilCtx context.Context
	assert.Nil(t, ErrorSanitizerFromCtx(nilCtx))
	assert.Nil(t, ErrorSanitizerFromCtx(context.Background()))

	// Sanitizer returning nil suppresses logging/trace capture without panicking and returns original error.
	logRecorder, logOut := output.Recorder(level.Trace)
	l := sypl.New("customapm-sanitizer-nil", logOut)

	ctx := ContextWithErrorSanitizer(context.Background(), func(error) error { return nil })
	ctx, ender := Trace(ctx, "pipeline", "pipe-nil-san", status.Runnning, l, nil)
	orig := errors.New("raw-secret")

	got := TraceError(ctx, orig, l, nil)
	ender.End()
	assert.Equal(t, orig, got)

	for _, msg := range logRecorder.Messages() {
		assert.NotEqual(t, level.Error, msg.Level)
	}
}

func TestTraceError_concurrentDedupIsRaceFree(t *testing.T) {
	ctx, ender := Trace(context.Background(), "pipeline", "concurrent-dedup", status.Runnning, nil, nil)
	defer ender.End()

	shared := errors.New("shared-cause")
	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			wrapped := customerror.NewFailedToError("op", customerror.WithError(shared))
			_ = TraceError(ctx, wrapped, nil, nil)
		}()
	}
	wg.Wait()
}
