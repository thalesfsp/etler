package pipeline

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
	"github.com/thalesfsp/etler/v5/internal/logging"
	"github.com/thalesfsp/etler/v5/processor"
	"github.com/thalesfsp/etler/v5/stage"
	"github.com/thalesfsp/etler/v5/task"
	"github.com/thalesfsp/status"
	"github.com/thalesfsp/sypl/v2"
	"github.com/thalesfsp/sypl/v2/level"
	"github.com/thalesfsp/sypl/v2/output"
)

type pipelineNilStatus struct {
	IPipeline[int, int]
}

func (p *pipelineNilStatus) GetStatus() *expvar.String { return nil }

func TestPipeline_NewWithOptions(t *testing.T) {
	t.Run("positive applies all options at construction", func(t *testing.T) {
		rec, out := output.Recorder(level.Trace)
		l := sypl.New("pipeline-opt-logger", out)

		var finishedCount atomic.Int32
		p, err := NewWithOptions(
			"pipeline-with-options",
			"options test",
			false,
			[]stage.IStage[int, int]{newIdentityStage(t, "pipeline-with-options-s1")},
			WithLogger[int, int](l),
			WithConcurrentRuns[int, int](true),
			WithRetainFinalTaskOnly[int, int](true),
			WithErrorSanitizer[int, int](func(err error) error { return errors.New("redacted") }),
			WithOnFinished[int, int](func(_ context.Context, _ IPipeline[int, int], _ task.Task[int, int], _ []task.Task[int, int]) {
				finishedCount.Add(1)
			}),
		)
		require.NoError(t, err)
		assert.Same(t, l, p.GetLogger())

		concrete := p.(*Pipeline[int, int])
		assert.True(t, concrete.GetConcurrentRuns())
		assert.True(t, concrete.GetRetainFinalTaskOnly())
		assert.NotNil(t, concrete.GetErrorSanitizer())

		tasks, err := p.Run(context.Background(), []int{1, 2})
		require.NoError(t, err)
		require.Len(t, tasks, 1)
		assert.Equal(t, int32(1), finishedCount.Load())
		assert.NotEmpty(t, rec.Messages())
	})

	t.Run("negative rejects invalid options", func(t *testing.T) {
		stg := newIdentityStage(t, "pipeline-opt-neg-s1")

		_, err := NewWithOptions("p1", "nil opt", false, []stage.IStage[int, int]{stg}, nil)
		require.Error(t, err)

		_, err = NewWithOptions("p2", "nil return", false, []stage.IStage[int, int]{stg}, func(IPipeline[int, int]) IPipeline[int, int] {
			return nil
		})
		require.Error(t, err)

		var typedNil *Pipeline[int, int]
		_, err = NewWithOptions("p3", "typed nil", false, []stage.IStage[int, int]{stg}, func(IPipeline[int, int]) IPipeline[int, int] {
			return typedNil
		})
		require.Error(t, err)

		_, err = NewWithOptions("p4", "nil logger", false, []stage.IStage[int, int]{stg}, WithLogger[int, int](nil))
		require.Error(t, err)

		_, err = NewWithOptions("p5", "nil metric", false, []stage.IStage[int, int]{stg}, func(p IPipeline[int, int]) IPipeline[int, int] {
			return &pipelineNilStatus{IPipeline: p}
		})
		require.Error(t, err)
	})
}

func TestPipeline_contextCancellation(t *testing.T) {
	t.Run("negative canceled at entry returns via onError without running stages", func(t *testing.T) {
		var calls atomic.Int32
		proc, err := processor.New("pipe-entry-cancel-proc", "count", func(_ context.Context, in []int) ([]int, error) {
			calls.Add(1)

			return in, nil
		})
		require.NoError(t, err)

		stg, err := stage.New("pipe-entry-cancel-stage", "stage", converter.MustDefault(func(_ context.Context, v int) (int, error) {
			return v, nil
		}), proc)
		require.NoError(t, err)

		p, err := New("pipe-entry-cancel", "entry cancel", false, stg)
		require.NoError(t, err)

		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		out, err := p.Run(ctx, []int{1})
		assert.Nil(t, out)
		require.ErrorIs(t, err, context.Canceled)
		assert.Zero(t, calls.Load())
		assert.Equal(t, status.Failed.String(), p.GetStatus().Value())
		assert.Equal(t, int64(1), p.GetCounterFailed().Value())
	})

	t.Run("negative canceled before second sequential stage stops early", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		var s2Calls atomic.Int32
		p1, err := processor.New("pipe-seq-cancel-p1", "succeeds", func(_ context.Context, in []int) ([]int, error) {
			return in, nil
		})
		require.NoError(t, err)

		p2, err := processor.New("pipe-seq-cancel-p2", "skipped", func(_ context.Context, in []int) ([]int, error) {
			s2Calls.Add(1)

			return in, nil
		})
		require.NoError(t, err)

		idConv := converter.MustDefault(func(_ context.Context, v int) (int, error) { return v, nil })
		s1, err := stage.NewWithOptions(
			"pipe-seq-cancel-s1",
			"s1",
			idConv,
			[]processor.IProcessor[int]{p1},
			stage.WithOnFinished[int, int](func(_ context.Context, _ stage.IStage[int, int], _, _ task.Task[int, int]) {
				cancel()
			}),
		)
		require.NoError(t, err)
		s2, err := stage.New("pipe-seq-cancel-s2", "s2", idConv, p2)
		require.NoError(t, err)

		p, err := New("pipe-seq-cancel", "seq cancel", false, s1, s2)
		require.NoError(t, err)

		_, err = p.Run(ctx, []int{1})
		require.ErrorIs(t, err, context.Canceled)
		assert.Zero(t, s2Calls.Load())
		assert.Equal(t, status.Failed.String(), p.GetStatus().Value())
	})
}

func TestPipeline_concurrentRuns(t *testing.T) {
	bothEntered := make(chan struct{})
	var inFlight atomic.Int32

	proc, err := processor.New("conc-runs-proc", "blocks until 2 in flight", func(ctx context.Context, in []int) ([]int, error) {
		if inFlight.Add(1) == 2 {
			close(bothEntered)
		}
		defer inFlight.Add(-1)

		select {
		case <-bothEntered:
		case <-ctx.Done():
			return nil, ctx.Err()
		}

		out := make([]int, len(in))
		for i, v := range in {
			out[i] = v + 10
		}

		return out, nil
	})
	require.NoError(t, err)

	stg, err := stage.New("conc-runs-stage", "stage", converter.MustDefault(func(_ context.Context, v int) (int, error) {
		return v, nil
	}), proc)
	require.NoError(t, err)

	p, err := NewWithOptions(
		"conc-runs-pipeline",
		"allows concurrent overlapping runs",
		false,
		[]stage.IStage[int, int]{stg},
		WithConcurrentRuns[int, int](true),
	)
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	var wg sync.WaitGroup
	for i := range 2 {
		wg.Add(1)
		go func(val int) {
			defer wg.Done()
			tasks, runErr := p.Run(ctx, []int{val})
			require.NoError(t, runErr)
			require.Len(t, tasks, 1)
			assert.Equal(t, []int{val + 10}, tasks[0].ConvertedData)
		}(i)
	}
	wg.Wait()

	assert.Equal(t, int64(2), p.GetCounterRunning().Value())
	assert.Equal(t, int64(2), p.GetCounterDone().Value())
	assert.Equal(t, status.Created.String(), p.GetStatus().Value())
	assert.Equal(t, int64(0), p.GetProgress().Value())
}

func TestPipeline_retainFinalTaskOnly(t *testing.T) {
	makeAddStage := func(name string, add int) stage.IStage[int, int] {
		pr, err := processor.New(name+"-proc", "add", func(_ context.Context, in []int) ([]int, error) {
			out := make([]int, len(in))
			for i, v := range in {
				out[i] = v + add
			}

			return out, nil
		})
		require.NoError(t, err)

		s, err := stage.New(name, "stage", converter.MustDefault(func(_ context.Context, v int) (int, error) {
			return v, nil
		}), pr)
		require.NoError(t, err)

		return s
	}

	s1 := makeAddStage("retain-s1", 1)
	s2 := makeAddStage("retain-s2", 2)
	s3 := makeAddStage("retain-s3", 3)

	t.Run("positive sequential mode returns only final stage task", func(t *testing.T) {
		p, err := NewWithOptions(
			"retain-final-seq",
			"retain final only",
			false,
			[]stage.IStage[int, int]{s1, s2, s3},
			WithRetainFinalTaskOnly[int, int](true),
		)
		require.NoError(t, err)

		tasks, err := p.Run(context.Background(), []int{10})
		require.NoError(t, err)
		require.Len(t, tasks, 1)
		assert.Equal(t, []int{16}, tasks[0].ConvertedData)
	})

	t.Run("negative default retains all stage tasks", func(t *testing.T) {
		p, err := New("retain-all-seq", "retain all", false, s1, s2, s3)
		require.NoError(t, err)

		tasks, err := p.Run(context.Background(), []int{10})
		require.NoError(t, err)
		require.Len(t, tasks, 3)
		assert.Equal(t, []int{11}, tasks[0].ConvertedData)
		assert.Equal(t, []int{13}, tasks[1].ConvertedData)
		assert.Equal(t, []int{16}, tasks[2].ConvertedData)
	})
}

func TestPipeline_errorSanitizerAndDedup(t *testing.T) {
	rec, out := output.Recorder(level.Trace)
	l := sypl.New("pipe-sanitizer-logger", out)

	secretErr := errors.New("secret-db-password")
	failProc, err := processor.New(
		"pipe-san-proc",
		"fails with secret",
		func(_ context.Context, _ []int) ([]int, error) {
			return nil, secretErr
		},
		processor.WithLogger[int](l),
	)
	require.NoError(t, err)

	stg, err := stage.NewWithOptions(
		"pipe-san-stage",
		"stage",
		converter.MustDefault(func(_ context.Context, v int) (int, error) { return v, nil }),
		[]processor.IProcessor[int]{failProc},
		stage.WithLogger[int, int](l),
	)
	require.NoError(t, err)

	p, err := NewWithOptions(
		"pipe-san",
		"sanitizes logged errors",
		false,
		[]stage.IStage[int, int]{stg},
		WithLogger[int, int](l),
		WithErrorSanitizer[int, int](func(error) error {
			return errors.New("sanitized-failure")
		}),
	)
	require.NoError(t, err)

	_, runErr := p.Run(context.Background(), []int{1})
	require.ErrorIs(t, runErr, secretErr)

	var errorLogs []string
	for _, msg := range rec.Messages() {
		if msg.Level == level.Error {
			errorLogs = append(errorLogs, msg.OriginalContent)
		}
	}

	require.Len(t, errorLogs, 1, "error should be logged once due to duplicate-trace guard")
	assert.Contains(t, errorLogs[0], "sanitized-failure")
	assert.NotContains(t, errorLogs[0], "secret-db-password")
}

func TestPipeline_concurrentRunsStress32Goroutines(t *testing.T) {
	silent := logging.NewSilentLogger("pipe-stress-32")

	proc, err := processor.New(
		"pipe-stress-32-proc",
		"add 1",
		func(_ context.Context, in []int) ([]int, error) {
			out := make([]int, len(in))
			for i, v := range in {
				out[i] = v + 1
			}

			return out, nil
		},
		processor.WithLogger[int](silent),
	)
	require.NoError(t, err)

	conv, err := converter.New(
		"pipe-stress-32-conv",
		"double",
		func(_ context.Context, in int) (int, error) {
			return in * 2, nil
		},
		converter.WithLogger[int, int](silent),
	)
	require.NoError(t, err)

	stg, err := stage.NewWithOptions(
		"pipe-stress-32-stage",
		"stage",
		conv,
		[]processor.IProcessor[int]{proc},
		stage.WithLogger[int, int](silent),
	)
	require.NoError(t, err)

	p, err := NewWithOptions(
		"pipe-stress-32",
		"32-goroutine stress",
		false,
		[]stage.IStage[int, int]{stg},
		WithLogger[int, int](silent),
		WithConcurrentRuns[int, int](true),
		WithRetainFinalTaskOnly[int, int](true),
	)
	require.NoError(t, err)

	const workers = 32
	const iters = 20

	var wg sync.WaitGroup
	start := make(chan struct{})

	for w := range workers {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			<-start
			for it := range iters {
				val := worker*iters + it
				tasks, runErr := p.Run(context.Background(), []int{val})
				require.NoError(t, runErr)
				require.Len(t, tasks, 1)
				assert.Equal(t, []int{(val + 1) * 2}, tasks[0].ConvertedData)
			}
		}(w)
	}

	close(start)
	wg.Wait()

	assert.Equal(t, int64(workers*iters), p.GetCounterRunning().Value())
	assert.Equal(t, int64(workers*iters), p.GetCounterDone().Value())
}

func TestPipeline_concurrentStage_failFastCancelsSiblingsAndWaits(t *testing.T) {
	boom := errors.New("stage-boom")
	siblingStarted := make(chan struct{})
	siblingCanceled := atomic.Bool{}
	var inFlight atomic.Int32

	slowProc, err := processor.New("pipe-conc-slow", "waits for cancel", func(ctx context.Context, in []int) ([]int, error) {
		inFlight.Add(1)
		defer inFlight.Add(-1)
		close(siblingStarted)

		<-ctx.Done()
		siblingCanceled.Store(true)

		return nil, ctx.Err()
	})
	require.NoError(t, err)

	failProc, err := processor.New("pipe-conc-fail", "fails after slow starts", func(_ context.Context, _ []int) ([]int, error) {
		<-siblingStarted

		return nil, boom
	})
	require.NoError(t, err)

	idConv := converter.MustDefault(func(_ context.Context, v int) (int, error) { return v, nil })
	slowStage, err := stage.New("pipe-conc-slow-stage", "slow", idConv, slowProc)
	require.NoError(t, err)
	failStage, err := stage.New("pipe-conc-fail-stage", "fail", idConv, failProc)
	require.NoError(t, err)

	p, err := New("pipe-conc-failfast", "concurrent stage fail-fast", true, slowStage, failStage)
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	_, err = p.Run(ctx, []int{1})
	require.Error(t, err)
	assert.ErrorIs(t, err, boom)
	assert.True(t, siblingCanceled.Load(), "sibling stage must receive fail-fast cancellation")
	assert.Zero(t, inFlight.Load(), "Pipeline.Run must wait for all stages to exit before returning")
}
