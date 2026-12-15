package pipeline

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thalesfsp/etler/v5/checkpoint"
	"github.com/thalesfsp/etler/v5/task"
)

type slowSaveStore struct {
	*checkpoint.Memory
	delay time.Duration
}

func (s *slowSaveStore) Save(ctx context.Context, runID string, record checkpoint.Record) error {
	select {
	case <-time.After(s.delay):
		return s.Memory.Save(ctx, runID, record)
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestRunChunks_discardTasksAfterCommit(t *testing.T) {
	chunks := twelveChunks(t)[:3]

	t.Run("positive discards tasks on done chunks while Commit still receives them", func(t *testing.T) {
		p := newChunkPipeline(t, "chunks-discard-tasks", &chunkRecorder{})
		committed := 0

		results, err := RunChunks(context.Background(), p, "run-discard", chunks, ChunkOptions[int, int]{
			DiscardTasksAfterCommit: true,
			Commit: func(_ context.Context, _ string, tasks []task.Task[int, int]) error {
				require.Len(t, tasks, 1)
				committed++

				return nil
			},
		})
		require.NoError(t, err)
		require.Len(t, results, 3)
		assert.Equal(t, 3, committed)
		for _, res := range results {
			assert.Equal(t, checkpoint.StatusDone, res.Status)
			assert.Nil(t, res.Tasks)
		}
	})

	t.Run("negative default retains tasks", func(t *testing.T) {
		p := newChunkPipeline(t, "chunks-keep-tasks", &chunkRecorder{})
		results, err := RunChunks(context.Background(), p, "run-keep", chunks, ChunkOptions[int, int]{})
		require.NoError(t, err)
		require.Len(t, results, 3)
		for _, res := range results {
			assert.NotNil(t, res.Tasks)
		}
	})
}

func TestRunChunks_saveTimeout(t *testing.T) {
	chunks := twelveChunks(t)[:2]

	t.Run("positive completes when store Save finishes before timeout", func(t *testing.T) {
		p := newChunkPipeline(t, "chunks-save-timeout-ok", &chunkRecorder{})
		store := &slowSaveStore{Memory: checkpoint.NewMemory(), delay: 5 * time.Millisecond}

		results, err := RunChunks(context.Background(), p, "run-ok", chunks, ChunkOptions[int, int]{
			Store:       store,
			SaveTimeout: 500 * time.Millisecond,
		})
		require.NoError(t, err)
		require.Len(t, results, 2)
	})

	t.Run("negative fails with DeadlineExceeded when Save exceeds SaveTimeout", func(t *testing.T) {
		p := newChunkPipeline(t, "chunks-save-timeout-fail", &chunkRecorder{})
		store := &slowSaveStore{Memory: checkpoint.NewMemory(), delay: 200 * time.Millisecond}

		results, err := RunChunks(context.Background(), p, "run-timeout", chunks, ChunkOptions[int, int]{
			Store:       store,
			SaveTimeout: 15 * time.Millisecond,
		})
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.Len(t, results, 1)
		assert.Contains(t, results[0].Err.Error(), "save checkpoint")
	})
}

func TestRunChunks_sanitizeError(t *testing.T) {
	chunks := twelveChunks(t)[:2]
	store := checkpoint.NewMemory()
	p := newChunkPipeline(t, "chunks-sanitize-err", &chunkRecorder{failOn: map[int]bool{0: true}})

	results, err := RunChunks(context.Background(), p, "run-san", chunks, ChunkOptions[int, int]{
		Store: store,
		SanitizeError: func(e error) string {
			return "redacted-chunk-error"
		},
	})
	require.ErrorIs(t, err, errChunk)
	require.Len(t, results, 1)
	assert.ErrorIs(t, results[0].Err, errChunk)

	records, loadErr := store.Load(context.Background(), "run-san")
	require.NoError(t, loadErr)
	assert.Equal(t, "redacted-chunk-error", records["0"].Error)

	// Negative control: nil SanitizeError stores raw error string.
	store2 := checkpoint.NewMemory()
	p2 := newChunkPipeline(t, "chunks-raw-err", &chunkRecorder{failOn: map[int]bool{0: true}})
	_, err = RunChunks(context.Background(), p2, "run-raw", chunks, ChunkOptions[int, int]{Store: store2})
	require.ErrorIs(t, err, errChunk)

	records2, loadErr := store2.Load(context.Background(), "run-raw")
	require.NoError(t, loadErr)
	assert.Contains(t, records2["0"].Error, errChunk.Error())
}
