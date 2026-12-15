package checkpoint

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStores_implementDeleterAndCheckContext(t *testing.T) {
	dir := t.TempDir()

	fileStore, err := NewFile(filepath.Join(dir, "file.json"))
	require.NoError(t, err)

	logStore, err := NewLogFile(filepath.Join(dir, "log.jsonl"))
	require.NoError(t, err)

	allStores := map[string]interface {
		Store
		Deleter
	}{
		"memory":  NewMemory(),
		"file":    fileStore,
		"logfile": logStore,
	}

	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	for name, store := range allStores {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()

			require.NoError(t, store.Save(ctx, "run-a", Record{Key: "0", Status: StatusDone}))
			require.NoError(t, store.Save(ctx, "run-a", Record{Key: "1", Status: StatusFailed, Error: "err"}))
			require.NoError(t, store.Save(ctx, "run-b", Record{Key: "0", Status: StatusDone}))

			// Delete removes run-a only.
			require.NoError(t, store.Delete(ctx, "run-a"))

			aRecs, err := store.Load(ctx, "run-a")
			require.NoError(t, err)
			assert.Empty(t, aRecs)

			bRecs, err := store.Load(ctx, "run-b")
			require.NoError(t, err)
			assert.Len(t, bRecs, 1)

			// Deleting an unknown run is a no-op.
			require.NoError(t, store.Delete(ctx, "unknown-run"))

			// Negative: canceled context fails Load, Save, Delete.
			_, err = store.Load(canceledCtx, "run-b")
			require.ErrorIs(t, err, context.Canceled)

			err = store.Save(canceledCtx, "run-b", Record{Key: "1", Status: StatusDone})
			require.ErrorIs(t, err, context.Canceled)

			err = store.Delete(canceledCtx, "run-b")
			require.ErrorIs(t, err, context.Canceled)
		})
	}
}

func TestFile_deleteMissingFileAndRenameFailureCleanup(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()

	t.Run("positive delete before any save does not create file", func(t *testing.T) {
		path := filepath.Join(dir, "absent.json")
		f, err := NewFile(path)
		require.NoError(t, err)

		require.NoError(t, f.Delete(ctx, "run-1"))
		_, statErr := os.Stat(path)
		assert.ErrorIs(t, statErr, os.ErrNotExist)
	})

	t.Run("negative rename failure removes temporary file", func(t *testing.T) {
		targetDir := filepath.Join(dir, "nonempty-dir")
		require.NoError(t, os.Mkdir(targetDir, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(targetDir, "keep"), []byte("x"), 0o600))

		// Bypass read() by writing valid JSON? Wait: targetDir is a directory so read() fails;
		// instead test rename failure when target becomes a non-empty directory after read() —
		// or test write() directly since we are in package checkpoint.
		f, err := NewFile(targetDir)
		require.NoError(t, err)

		err = f.write(map[string]map[string]Record{"run": {"0": {Key: "0", Status: StatusDone}}})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "replace checkpoint file")

		_, statErr := os.Stat(targetDir + ".tmp")
		assert.ErrorIs(t, statErr, os.ErrNotExist, "tmp file must be cleaned up on rename failure")
	})
}

func TestLogFile_behaviorAndErrors(t *testing.T) {
	ctx := context.Background()

	t.Run("negative empty path rejected", func(t *testing.T) {
		lf, err := NewLogFile("")
		assert.Nil(t, lf)
		require.Error(t, err)
	})

	t.Run("positive append replay persistence and large record", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "checkpoints.jsonl")
		lf, err := NewLogFile(path)
		require.NoError(t, err)

		at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
		bigErr := strings.Repeat("x", 128*1024)

		require.NoError(t, lf.Save(ctx, "run-1", Record{Key: "k1", Status: StatusFailed, Error: bigErr, Attempts: 1, UpdatedAt: at}))
		require.NoError(t, lf.Save(ctx, "run-1", Record{Key: "k1", Status: StatusDone, Attempts: 2, UpdatedAt: at}))
		require.NoError(t, lf.Save(ctx, "run-2", Record{Key: "k2", Status: StatusDone, Attempts: 1, UpdatedAt: at}))

		// Reload from fresh instance.
		lf2, err := NewLogFile(path)
		require.NoError(t, err)

		r1, err := lf2.Load(ctx, "run-1")
		require.NoError(t, err)
		require.Len(t, r1, 1)
		assert.Equal(t, StatusDone, r1["k1"].Status)
		assert.Equal(t, 2, r1["k1"].Attempts)

		// Delete run-1 compacts file and preserves run-2 without leaving temp files.
		require.NoError(t, lf2.Delete(ctx, "run-1"))

		r1After, err := lf2.Load(ctx, "run-1")
		require.NoError(t, err)
		assert.Empty(t, r1After)

		r2After, err := lf2.Load(ctx, "run-2")
		require.NoError(t, err)
		require.Len(t, r2After, 1)
		assert.Equal(t, StatusDone, r2After["k2"].Status)

		matches, err := filepath.Glob(path + ".*.tmp")
		require.NoError(t, err)
		assert.Empty(t, matches)
	})

	t.Run("positive concurrent saves are race-free and lossless", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "concurrent.jsonl")
		lf, err := NewLogFile(path)
		require.NoError(t, err)

		var wg sync.WaitGroup
		for i := range 20 {
			wg.Add(1)
			go func(n int) {
				defer wg.Done()
				assert.NoError(t, lf.Save(ctx, "run", Record{Key: string(rune('a' + n)), Status: StatusDone}))
			}(i)
		}
		wg.Wait()

		recs, err := lf.Load(ctx, "run")
		require.NoError(t, err)
		assert.Len(t, recs, 20)
	})

	t.Run("negative invalid UTF-8 and corrupt JSONL", func(t *testing.T) {
		dir := t.TempDir()
		lf, err := NewLogFile(filepath.Join(dir, "bad.jsonl"))
		require.NoError(t, err)

		_, err = lf.Load(ctx, "run-\xff")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "UTF-8")

		err = lf.Save(ctx, "run-\xff", Record{Key: "0"})
		require.Error(t, err)

		err = lf.Save(ctx, "run", Record{Key: "\xff"})
		require.Error(t, err)

		err = lf.Delete(ctx, "run-\xff")
		require.Error(t, err)

		corruptPath := filepath.Join(dir, "corrupt.jsonl")
		require.NoError(t, os.WriteFile(corruptPath, []byte("{not json\n"), 0o600))
		lfCorrupt, err := NewLogFile(corruptPath)
		require.NoError(t, err)

		_, err = lfCorrupt.Load(ctx, "run")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "decode checkpoint log file")
	})
}
