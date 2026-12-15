package converter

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

func TestConverter_entryCanceledContextSkipsFunc(t *testing.T) {
	var calls atomic.Int32
	c, err := New(
		"conv-canceled-entry",
		"checks ctx before func",
		func(_ context.Context, in int) (int, error) {
			calls.Add(1)

			return in, nil
		},
	)
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	out, err := c.Run(ctx, 10)
	assert.Zero(t, out)
	require.ErrorIs(t, err, context.Canceled)
	assert.Zero(t, calls.Load())
	assert.Equal(t, status.Failed.String(), c.GetStatus().Value())
	assert.Equal(t, int64(1), c.GetCounterFailed().Value())
}

func TestConverter_withLogger(t *testing.T) {
	t.Run("positive custom logger receives logs", func(t *testing.T) {
		rec, out := output.Recorder(level.Trace)
		l := sypl.New("custom-conv-logger", out)

		c, err := New(
			"conv-with-logger",
			"uses custom logger",
			func(_ context.Context, in int) (int, error) { return in, nil },
			WithLogger[int, int](l),
		)
		require.NoError(t, err)
		assert.Same(t, l, c.GetLogger())

		got, err := c.Run(context.Background(), 7)
		require.NoError(t, err)
		assert.Equal(t, 7, got)
		assert.NotEmpty(t, rec.Messages())
	})

	t.Run("negative nil logger is rejected", func(t *testing.T) {
		c, err := New(
			"conv-nil-logger",
			"rejects nil logger",
			func(_ context.Context, in int) (int, error) { return in, nil },
			WithLogger[int, int](nil),
		)
		assert.Nil(t, c)
		assert.Error(t, err)
	})
}
