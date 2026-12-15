package storage

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thalesfsp/dal/v4/storage"
	"github.com/thalesfsp/params/v2/create"
)

type secretStorageItem struct {
	ID     string
	Secret string
}

type blockingStorage struct {
	storage.IStorage

	started        atomic.Int32
	inFlight       atomic.Int32
	canceled       atomic.Bool
	unblocked      chan struct{}
	failID         string
	failErr        error
	firstEnteredCh chan struct{}
}

func (s *blockingStorage) Create(
	ctx context.Context,
	id, _ string,
	_ any,
	_ *create.Create,
	_ ...storage.Func[*create.Create],
) (string, error) {
	if id == "prefix-"+s.failID {
		if s.firstEnteredCh != nil {
			select {
			case <-s.firstEnteredCh:
			case <-ctx.Done():
				return "", ctx.Err()
			}
		}

		return "", s.failErr
	}

	s.inFlight.Add(1)
	defer s.inFlight.Add(-1)

	if s.started.Add(1) == 1 && s.firstEnteredCh != nil {
		close(s.firstEnteredCh)
	}

	<-ctx.Done()
	s.canceled.Store(true)
	if s.unblocked != nil {
		close(s.unblocked)
	}

	return "", ctx.Err()
}

func TestStorage_hardening(t *testing.T) {
	t.Run("positive creates all items with concurrency 1 and 2", func(t *testing.T) {
		for _, conc := range []int{1, 2} {
			st := &stubStorage{}
			proc, err := New[secretStorageItem](st, conc, "ok-")
			require.NoError(t, err)

			items := []secretStorageItem{
				{ID: "1", Secret: "s1"},
				{ID: "2", Secret: "s2"},
			}
			out, err := proc.Run(context.Background(), items)
			require.NoError(t, err)
			assert.Equal(t, items, out)
			assert.Equal(t, int64(2), st.created.Load())
		}
	})

	t.Run("negative redacts raw item payload from error", func(t *testing.T) {
		boom := errors.New("write-failed")
		st := &stubStorage{failWith: boom}
		proc, err := New[secretStorageItem](st, 2, "redact-")
		require.NoError(t, err)

		_, err = proc.Run(context.Background(), []secretStorageItem{
			{ID: "item-1", Secret: "TOP_SECRET_CREDENTIAL_987"},
		})
		require.Error(t, err)
		assert.ErrorIs(t, err, boom)
		assert.NotContains(t, err.Error(), "TOP_SECRET_CREDENTIAL_987")
		assert.Contains(t, err.Error(), "item index 0")
	})

	t.Run("negative fail-fast cancels siblings and waits for exit", func(t *testing.T) {
		boom := errors.New("boom-storage")
		st := &blockingStorage{
			failID:         "fail",
			failErr:        boom,
			firstEnteredCh: make(chan struct{}),
			unblocked:      make(chan struct{}),
		}
		proc, err := New[secretStorageItem](st, 2, "prefix-")
		require.NoError(t, err)

		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()

		_, err = proc.Run(ctx, []secretStorageItem{
			{ID: "slow", Secret: "secret-slow"},
			{ID: "fail", Secret: "secret-fail"},
		})
		require.Error(t, err)
		assert.ErrorIs(t, err, boom)
		assert.True(t, st.canceled.Load(), "sibling worker must be canceled fail-fast")
		assert.Zero(t, st.inFlight.Load(), "Run must wait for all workers to exit")
		assert.NotContains(t, err.Error(), "secret-slow")
		assert.NotContains(t, err.Error(), "secret-fail")
	})
}
