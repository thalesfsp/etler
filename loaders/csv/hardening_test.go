package csv

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thalesfsp/etler/v5/loader"
)

type cancelingReader struct {
	chunks [][]byte
	idx    int
	cancel context.CancelFunc
}

func (r *cancelingReader) Read(p []byte) (int, error) {
	if r.idx >= len(r.chunks) {
		return 0, io.EOF
	}

	n := copy(p, r.chunks[r.idx])
	r.idx++
	if r.idx == 2 && r.cancel != nil {
		r.cancel()
	}

	return n, nil
}

func TestLoadContext_cancellation(t *testing.T) {
	type row struct {
		ID   string `csv:"id"`
		Name string `csv:"name"`
	}

	t.Run("positive active context loads all rows", func(t *testing.T) {
		out, err := LoadContext[[]row](context.Background(), strings.NewReader("id,name\n1,Alice\n2,Bob\n"))
		require.NoError(t, err)
		assert.Equal(t, []row{{ID: "1", Name: "Alice"}, {ID: "2", Name: "Bob"}}, out)
	})

	t.Run("negative canceled context before header fails immediately", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		out, err := LoadContext[[]row](ctx, strings.NewReader("id,name\n1,Alice\n"))
		assert.Nil(t, out)
		require.ErrorIs(t, err, context.Canceled)
	})

	t.Run("negative canceled context mid-stream stops row loop", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		r := &cancelingReader{
			chunks: [][]byte{
				[]byte("id,name\n1,Alice\n"),
				[]byte("2,Bob\n"),
			},
			cancel: cancel,
		}

		out, err := LoadContext[[]row](ctx, r)
		assert.Nil(t, out)
		require.ErrorIs(t, err, context.Canceled)
	})
}

func TestCSVLoader_New_upFrontValidationAndContext(t *testing.T) {
	type cyclicRow struct {
		Name string
		Next *cyclicRow
	}

	type ptrExpansionRow struct {
		Items *[]int `csv:"items" csv[]:"2"`
	}

	t.Run("negative cyclic row rejected in New", func(t *testing.T) {
		l, err := New[cyclicRow]()
		assert.Nil(t, l)
		require.ErrorContains(t, err, "cyclic CSV output type")
	})

	t.Run("negative unsupported csv[] expansion rejected in New", func(t *testing.T) {
		l, err := New[ptrExpansionRow]()
		assert.Nil(t, l)
		require.ErrorContains(t, err, "unsupported csv[] slice expansion")
	})

	t.Run("negative Run respects canceled context", func(t *testing.T) {
		type row struct {
			Name string `csv:"name"`
		}

		l, err := New[row]()
		require.NoError(t, err)

		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		out, err := l.Run(ctx, strings.NewReader("name\nAlice\n"))
		assert.Nil(t, out)
		require.ErrorIs(t, err, context.Canceled)
	})

	t.Run("negative WithLogger(nil) rejected", func(t *testing.T) {
		type row struct {
			Name string `csv:"name"`
		}

		l, err := New[row](loader.WithLogger[io.Reader, []row](nil))
		assert.Nil(t, l)
		require.Error(t, err)
	})
}
