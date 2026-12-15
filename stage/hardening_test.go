package stage

import (
	"context"
	"errors"
	"expvar"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thalesfsp/etler/v5/converter"
	"github.com/thalesfsp/etler/v5/internal/shared"
	"github.com/thalesfsp/etler/v5/processor"
	"github.com/thalesfsp/etler/v5/task"
	"github.com/thalesfsp/status"
	"github.com/thalesfsp/sypl/v2"
	"github.com/thalesfsp/sypl/v2/level"
	"github.com/thalesfsp/sypl/v2/output"
)

type stageNilStatus struct {
	IStage[int, int]
}

func (s *stageNilStatus) GetStatus() *expvar.String { return nil }

func TestStage_NewWithOptions(t *testing.T) {
	t.Run("positive applies WithOnFinished and WithLogger at construction", func(t *testing.T) {
		rec, out := output.Recorder(level.Trace)
		l := sypl.New("stage-opt-logger", out)

		var finishedCalled atomic.Bool
		proc, err := processor.New("stage-opt-proc", "id", func(_ context.Context, in []int) ([]int, error) {
			return in, nil
		})
		require.NoError(t, err)

		stg, err := NewWithOptions(
			"stage-with-options",
			"options test",
			identityConverter(),
			[]processor.IProcessor[int]{proc},
			WithLogger[int, int](l),
			WithOnFinished[int, int](func(_ context.Context, _ IStage[int, int], _, _ task.Task[int, int]) {
				finishedCalled.Store(true)
			}),
		)
		require.NoError(t, err)
		assert.Same(t, l, stg.GetLogger())

		_, err = stg.Run(context.Background(), task.MustNew[int, int]([]int{1}))
		require.NoError(t, err)
		assert.True(t, finishedCalled.Load())
		assert.NotEmpty(t, rec.Messages())
	})

	t.Run("negative rejects nil option, nil return, nil logger, and nil metric", func(t *testing.T) {
		proc, err := processor.New("stage-opt-neg-proc", "id", func(_ context.Context, in []int) ([]int, error) {
			return in, nil
		})
		require.NoError(t, err)

		_, err = NewWithOptions("s1", "nil opt", identityConverter(), []processor.IProcessor[int]{proc}, nil)
		require.Error(t, err)

		_, err = NewWithOptions("s2", "nil return", identityConverter(), []processor.IProcessor[int]{proc}, func(IStage[int, int]) IStage[int, int] {
			return nil
		})
		require.Error(t, err)

		var typedNil *Stage[int, int]
		_, err = NewWithOptions("s3", "typed nil", identityConverter(), []processor.IProcessor[int]{proc}, func(IStage[int, int]) IStage[int, int] {
			return typedNil
		})
		require.Error(t, err)

		_, err = NewWithOptions("s4", "nil logger", identityConverter(), []processor.IProcessor[int]{proc}, WithLogger[int, int](nil))
		require.Error(t, err)

		_, err = NewWithOptions("s5", "nil metric", identityConverter(), []processor.IProcessor[int]{proc}, func(s IStage[int, int]) IStage[int, int] {
			return &stageNilStatus{IStage: s}
		})
		require.Error(t, err)
	})
}

func TestStage_contextCancellation(t *testing.T) {
	t.Run("negative canceled at entry skips all processors and marks failed", func(t *testing.T) {
		var calls atomic.Int32
		proc, err := processor.New("stage-entry-cancel-proc", "id", func(_ context.Context, in []int) ([]int, error) {
			calls.Add(1)

			return in, nil
		})
		require.NoError(t, err)

		stg, err := New("stage-entry-cancel", "entry cancel", identityConverter(), proc)
		require.NoError(t, err)

		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		_, err = stg.Run(ctx, task.MustNew[int, int]([]int{1}))
		require.ErrorIs(t, err, context.Canceled)
		assert.Zero(t, calls.Load())
		assert.Equal(t, status.Failed.String(), stg.GetStatus().Value())
		assert.Equal(t, int64(1), stg.GetCounterFailed().Value())
	})

	t.Run("negative canceled between processors stops before second processor", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		var p2Calls atomic.Int32
		p1, err := processor.New("stage-mid-cancel-p1", "cancels", func(_ context.Context, in []int) ([]int, error) {
			cancel()

			return in, nil
		})
		require.NoError(t, err)

		p2, err := processor.New("stage-mid-cancel-p2", "skipped", func(_ context.Context, in []int) ([]int, error) {
			p2Calls.Add(1)

			return in, nil
		})
		require.NoError(t, err)

		stg, err := New("stage-mid-cancel", "mid cancel", identityConverter(), p1, p2)
		require.NoError(t, err)

		_, err = stg.Run(ctx, task.MustNew[int, int]([]int{1}))
		require.ErrorIs(t, err, context.Canceled)
		assert.Zero(t, p2Calls.Load())
		assert.Equal(t, status.Failed.String(), stg.GetStatus().Value())
		assert.Equal(t, int64(1), stg.GetCounterFailed().Value())
	})
}

func TestStage_failFastCancelsSiblingAsyncProcessors(t *testing.T) {
	t.Run("negative sync processor failure cancels running async processor", func(t *testing.T) {
		asyncStarted := make(chan struct{})
		asyncCanceled := make(chan struct{})
		boom := errors.New("sync-boom")

		asyncProc, err := processor.New(
			"failfast-async-sibling",
			"waits for cancellation",
			func(ctx context.Context, in []int) ([]int, error) {
				close(asyncStarted)
				<-ctx.Done()
				close(asyncCanceled)

				return nil, ctx.Err()
			},
			processor.WithAsync[int](true),
		)
		require.NoError(t, err)

		syncFail, err := processor.New(
			"failfast-sync-fail",
			"waits for async start then fails",
			func(_ context.Context, _ []int) ([]int, error) {
				<-asyncStarted

				return nil, boom
			},
		)
		require.NoError(t, err)

		stg, err := New("stage-failfast-sync", "failfast", identityConverter(), asyncProc, syncFail)
		require.NoError(t, err)

		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()

		_, err = stg.Run(ctx, task.MustNew[int, int]([]int{1}))
		require.ErrorIs(t, err, boom)
		select {
		case <-asyncCanceled:
		default:
			t.Fatal("async sibling was not canceled before stage.Run returned")
		}
	})

	t.Run("negative async processor failure cancels other async sibling", func(t *testing.T) {
		async1Started := make(chan struct{})
		async1Canceled := make(chan struct{})
		boom := errors.New("async-boom")

		async1, err := processor.New(
			"failfast-async-1",
			"waits for cancellation",
			func(ctx context.Context, in []int) ([]int, error) {
				close(async1Started)
				<-ctx.Done()
				close(async1Canceled)

				return nil, ctx.Err()
			},
			processor.WithAsync[int](true),
		)
		require.NoError(t, err)

		async2, err := processor.New(
			"failfast-async-2",
			"fails fast",
			func(_ context.Context, _ []int) ([]int, error) {
				<-async1Started

				return nil, boom
			},
			processor.WithAsync[int](true),
		)
		require.NoError(t, err)

		stg, err := New("stage-failfast-async", "failfast async", identityConverter(), async1, async2)
		require.NoError(t, err)

		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()

		_, err = stg.Run(ctx, task.MustNew[int, int]([]int{1}))
		require.ErrorIs(t, err, boom)
		select {
		case <-async1Canceled:
		default:
			t.Fatal("async sibling 1 was not canceled fail-fast")
		}
	})
}

func TestStage_statelessRunSkipsSharedMutableMetrics(t *testing.T) {
	proc, err := processor.New("stage-stateless-proc", "double", func(_ context.Context, in []int) ([]int, error) {
		out := make([]int, len(in))
		for i, v := range in {
			out[i] = v * 2
		}

		return out, nil
	})
	require.NoError(t, err)

	stg, err := New("stage-stateless", "stateless", identityConverter(), proc)
	require.NoError(t, err)

	ctx := shared.ContextWithStatelessRun(context.Background())

	var wg sync.WaitGroup
	for i := range 10 {
		wg.Add(1)
		go func(v int) {
			defer wg.Done()
			out, runErr := stg.Run(ctx, task.MustNew[int, int]([]int{v}))
			require.NoError(t, runErr)
			assert.Equal(t, []int{v * 2}, out.ConvertedData)
		}(i)
	}
	wg.Wait()

	assert.Equal(t, status.Created.String(), stg.GetStatus().Value())
	assert.Equal(t, int64(0), stg.GetProgress().Value())
	assert.Equal(t, int64(10), stg.GetCounterRunning().Value())
	assert.Equal(t, int64(10), stg.GetCounterDone().Value())
}

func TestStage_converterConcurrentLoopHardening(t *testing.T) {
	t.Run("negative converter failure redacts item secret and cancels siblings and waits", func(t *testing.T) {
		type secretPayload struct {
			ID     string
			Secret string
		}

		boom := errors.New("convert-boom")
		siblingStarted := make(chan struct{})
		siblingCanceled := atomic.Bool{}
		var inFlight atomic.Int32

		conv, err := converter.New(
			"stage-conv-hardening",
			"fails on one item and blocks on sibling",
			func(ctx context.Context, in secretPayload) (string, error) {
				if in.ID == "fail" {
					<-siblingStarted

					return "", boom
				}

				inFlight.Add(1)
				defer inFlight.Add(-1)
				close(siblingStarted)

				<-ctx.Done()
				siblingCanceled.Store(true)

				return "", ctx.Err()
			},
		)
		require.NoError(t, err)

		proc, err := processor.New("stage-conv-hardening-proc", "pass", func(_ context.Context, in []secretPayload) ([]secretPayload, error) {
			return in, nil
		})
		require.NoError(t, err)

		stg, err := New("stage-conv-hardening-stage", "stage", conv, proc)
		require.NoError(t, err)

		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()

		_, err = stg.Run(ctx, task.MustNew[secretPayload, string]([]secretPayload{
			{ID: "slow", Secret: "TOP_SECRET_PAYLOAD_1"},
			{ID: "fail", Secret: "TOP_SECRET_PAYLOAD_2"},
		}))
		require.Error(t, err)
		assert.ErrorIs(t, err, boom)
		assert.True(t, siblingCanceled.Load(), "sibling converter must be canceled fail-fast")
		assert.Zero(t, inFlight.Load(), "stage.Run must wait for all converter workers to exit")
		assert.NotContains(t, err.Error(), "TOP_SECRET_PAYLOAD_1")
		assert.NotContains(t, err.Error(), "TOP_SECRET_PAYLOAD_2")
	})
}
