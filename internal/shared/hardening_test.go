package shared

import (
	"context"
	"encoding/json"
	"errors"
	"expvar"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thalesfsp/status"
)

type valueMarshaler struct {
	Value string
}

func (m valueMarshaler) MarshalJSON() ([]byte, error) {
	if m.Value == "fail" {
		return nil, errors.New("marshal boom")
	}

	return json.Marshal(map[string]string{"v": m.Value})
}

func TestPauseController_Wait_deterministicCancellation(t *testing.T) {
	t.Run("positive unpaused active context returns nil", func(t *testing.T) {
		pc := NewPauseController()
		require.NoError(t, pc.Wait(context.Background()))
	})

	t.Run("negative unpaused canceled context returns context error", func(t *testing.T) {
		pc := NewPauseController()
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		err := pc.Wait(ctx)
		require.ErrorIs(t, err, context.Canceled)
	})

	t.Run("negative resumed while canceled returns context error deterministically", func(t *testing.T) {
		for range 50 {
			pc := NewPauseController()
			pc.Pause()

			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			pc.Resume()

			err := pc.Wait(ctx)
			require.ErrorIs(t, err, context.Canceled)
		}
	})
}

func TestMarshal_valueAndErrors(t *testing.T) {
	t.Run("positive marshals value and nil directly", func(t *testing.T) {
		b, err := Marshal(valueMarshaler{Value: "ok"})
		require.NoError(t, err)
		assert.JSONEq(t, `{"v":"ok"}`, string(b))

		nilBytes, err := Marshal(nil)
		require.NoError(t, err)
		assert.Equal(t, "null", string(nilBytes))
	})

	t.Run("negative marshaler error is wrapped", func(t *testing.T) {
		b, err := Marshal(valueMarshaler{Value: "fail"})
		assert.Nil(t, b)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "marshal boom")
	})
}

func TestExtractID_cachedPathsAndFallback(t *testing.T) {
	type InnerEmpty struct {
		ID string
	}

	type InnerPopulated struct {
		ID string
	}

	type multiEmbedded struct {
		InnerEmpty
		InnerPopulated
	}

	type fastStruct struct {
		Code string
		ID   int
	}

	t.Run("positive cached concrete paths and embedded fallback", func(t *testing.T) {
		assert.Equal(t, "42", ExtractID(fastStruct{Code: "c1", ID: 42}, ""))
		assert.Equal(t, "42", ExtractID(&fastStruct{Code: "c1", ID: 42}, ""))
		assert.Equal(t, "c1", ExtractID(fastStruct{Code: "c1", ID: 42}, "code"))
		assert.Equal(t, "second", ExtractID(multiEmbedded{
			InnerEmpty:     InnerEmpty{ID: ""},
			InnerPopulated: InnerPopulated{ID: "second"},
		}, ""))
	})

	t.Run("positive concurrent cached lookups are race-free", func(t *testing.T) {
		var wg sync.WaitGroup
		for i := range 20 {
			wg.Add(1)
			go func(n int) {
				defer wg.Done()
				assert.Equal(t, "c1", ExtractID(fastStruct{Code: "c1", ID: n}, "CODE"))
				assert.Empty(t, ExtractID(fastStruct{Code: "c1", ID: n}, "missing"))
			}(i)
		}
		wg.Wait()
	})

	t.Run("negative missing or invalid targets return empty", func(t *testing.T) {
		assert.Empty(t, ExtractID(fastStruct{Code: "c1", ID: 1}, "nonexistent"))
		assert.Empty(t, ExtractID((*fastStruct)(nil), ""))
		assert.Empty(t, ExtractID(12345, ""))
	})
}

func TestStatelessRunContext_andOnErrorHandler(t *testing.T) {
	t.Run("negative nil and background contexts are not stateless", func(t *testing.T) {
		var nilCtx context.Context
		assert.False(t, StatelessRunFromCtx(nilCtx))
		assert.False(t, StatelessRunFromCtx(context.Background()))
	})

	t.Run("positive stateless OnErrorHandler preserves status and increments failed", func(t *testing.T) {
		statusVar := new(expvar.String)
		statusVar.Set(status.Created.String())
		failed := new(expvar.Int)

		fake := &fakeMetrics{
			statusVar: statusVar,
			failed:    failed,
		}

		ctx := ContextWithStatelessRun(context.Background())
		assert.True(t, StatelessRunFromCtx(ctx))

		boom := errors.New("stateless boom")
		err := OnErrorHandler(ctx, fake, nil, boom, "process", "processor", "p1")
		require.ErrorIs(t, err, boom)
		assert.Equal(t, status.Created.String(), statusVar.Value())
		assert.Equal(t, int64(1), failed.Value())
	})
}
