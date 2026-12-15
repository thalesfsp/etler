package processor

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thalesfsp/etler/v5/internal/shared"
	"github.com/thalesfsp/status"
	"github.com/thalesfsp/sypl/v2"
	"github.com/thalesfsp/sypl/v2/level"
	"github.com/thalesfsp/sypl/v2/output"
)

func TestProcessor_entryCanceledContextSkipsFunc(t *testing.T) {
	t.Run("negative unpaused canceled context fails without calling func", func(t *testing.T) {
		var calls atomic.Int32
		p, err := New(
			"proc-canceled-unpaused",
			"checks ctx before func",
			func(_ context.Context, in []int) ([]int, error) {
				calls.Add(1)

				return in, nil
			},
		)
		require.NoError(t, err)

		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		out, err := p.Run(ctx, []int{1, 2})
		assert.Nil(t, out)
		require.ErrorIs(t, err, context.Canceled)
		assert.Zero(t, calls.Load())
		assert.Equal(t, status.Failed.String(), p.GetStatus().Value())
		assert.Equal(t, int64(1), p.GetCounterFailed().Value())
		assert.Equal(t, int64(0), p.GetCounterInterrupted().Value())
	})

	t.Run("negative paused canceled context records interrupted without calling func", func(t *testing.T) {
		var calls atomic.Int32
		p, err := New(
			"proc-canceled-paused",
			"checks pause interrupt",
			func(_ context.Context, in []int) ([]int, error) {
				calls.Add(1)

				return in, nil
			},
		)
		require.NoError(t, err)

		pc := shared.NewPauseController()
		pc.Pause()

		ctx, cancel := context.WithCancel(shared.ContextWithPause(context.Background(), pc))
		cancel()

		out, err := p.Run(ctx, []int{1})
		assert.Nil(t, out)
		require.ErrorIs(t, err, context.Canceled)
		assert.Zero(t, calls.Load())
		assert.Equal(t, status.Interrupted.String(), p.GetStatus().Value())
		assert.Equal(t, int64(1), p.GetCounterInterrupted().Value())
		assert.Equal(t, int64(0), p.GetCounterFailed().Value())
	})
}

func TestProcessor_withLogger(t *testing.T) {
	t.Run("positive custom logger receives logs", func(t *testing.T) {
		rec, out := output.Recorder(level.Trace)
		l := sypl.New("custom-proc-logger", out)

		p, err := New(
			"proc-with-logger",
			"uses custom logger",
			func(_ context.Context, in []int) ([]int, error) { return in, nil },
			WithLogger[int](l),
		)
		require.NoError(t, err)
		assert.Same(t, l, p.GetLogger())

		_, err = p.Run(context.Background(), []int{1})
		require.NoError(t, err)
		assert.NotEmpty(t, rec.Messages())
	})

	t.Run("negative nil logger is rejected", func(t *testing.T) {
		p, err := New(
			"proc-nil-logger",
			"rejects nil logger",
			func(_ context.Context, in []int) ([]int, error) { return in, nil },
			WithLogger[int](nil),
		)
		assert.Nil(t, p)
		assert.Error(t, err)
	})
}
