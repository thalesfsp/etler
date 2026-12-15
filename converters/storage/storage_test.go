package storage

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/thalesfsp/dal/v4/memory"
	"github.com/thalesfsp/etler/v5/converter"
	"github.com/thalesfsp/params/v2/retrieve"
)

// Test struct.
type Test struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func TestNew(t *testing.T) {
	tests := []Test{
		{
			ID:   "1",
			Name: "John",
		},
		{
			ID:   "2",
			Name: "Peter",
		},
	}

	buf := new(strings.Builder)

	memoryStorage, err := memory.New(context.Background())
	assert.NoError(t, err)
	t.Cleanup(func() {
		assert.NoError(t, memoryStorage.Close())
	})

	csvConverter, err := New(
		memoryStorage,
		"test",
		WithConverterOptions(
			converter.WithOnFinished(func(ctx context.Context, c converter.IConverter[[]Test, string], originalIn []Test, convertedOut string) {
				buf.WriteString(c.GetName() + " finished")
			}),
		),
	)
	assert.NoError(t, err)

	id, err := csvConverter.Run(context.Background(), tests)
	assert.NoError(t, err)

	loadedData := []Test{}

	assert.NoError(t, memoryStorage.Retrieve(context.Background(), id, "test", &loadedData, &retrieve.Retrieve{}))

	assert.Equal(t, tests, loadedData)
	assert.Equal(t, "storage finished", buf.String())
}
