package loader

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thalesfsp/status"
	"github.com/thalesfsp/sypl/v2"
	"github.com/thalesfsp/sypl/v2/level"
	"github.com/thalesfsp/sypl/v2/output"
)

func TestLoader_entryCanceledContextSkipsFunc(t *testing.T) {
	var calls atomic.Int32
	l, err := New(
		"loader-canceled-entry",
		"checks ctx before func",
		func(_ context.Context, in int) (int, error) {
			calls.Add(1)

			return in, nil
		},
	)
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	out, err := l.Run(ctx, 10)
	assert.Zero(t, out)
	require.ErrorIs(t, err, context.Canceled)
	assert.Zero(t, calls.Load())
	assert.Equal(t, status.Failed.String(), l.GetStatus().Value())
	assert.Equal(t, int64(1), l.GetCounterFailed().Value())
}

func TestLoader_withLogger(t *testing.T) {
	t.Run("positive custom logger receives logs", func(t *testing.T) {
		rec, out := output.Recorder(level.Trace)
		log := sypl.New("custom-loader-logger", out)

		l, err := New(
			"loader-with-logger",
			"uses custom logger",
			func(_ context.Context, in int) (int, error) { return in, nil },
			WithLogger[int, int](log),
		)
		require.NoError(t, err)
		assert.Same(t, log, l.GetLogger())

		got, err := l.Run(context.Background(), 7)
		require.NoError(t, err)
		assert.Equal(t, 7, got)
		assert.NotEmpty(t, rec.Messages())
	})

	t.Run("negative nil logger is rejected", func(t *testing.T) {
		l, err := New(
			"loader-nil-logger",
			"rejects nil logger",
			func(_ context.Context, in int) (int, error) { return in, nil },
			WithLogger[int, int](nil),
		)
		assert.Nil(t, l)
		assert.Error(t, err)
	})
}
