package metrics

import (
	"expvar"
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thalesfsp/status"
)

var hardeningMetricCounter atomic.Uint64

func TestMetricsPattern_skipsPublishAndFormattingWhenDisabled(t *testing.T) {
	t.Setenv(PublishEnvVar, "")

	id := hardeningMetricCounter.Add(1)
	subject := fmt.Sprintf("unpublished-%d", id)

	s := NewStringWithPattern("unit", subject, status.Name)
	i := NewIntWithPattern("unit", subject, status.Done)

	require.NotNil(t, s)
	require.NotNil(t, i)
	assert.Equal(t, status.Created.String(), s.Value())
	assert.Equal(t, int64(0), i.Value())

	assert.Nil(t, expvar.Get(fmt.Sprintf("%s.unit.%s.%s", Name, subject, status.Name)))
	assert.Nil(t, expvar.Get(fmt.Sprintf("%s.unit.%s.%s.%s", Name, subject, status.Done, DefaultMetricCounterLabel)))

	allocs := testing.AllocsPerRun(100, func() {
		_ = NewStringWithPattern("unit", "alloc-check", status.Name)
		_ = NewIntWithPattern("unit", "alloc-check", status.Done)
	})
	assert.LessOrEqual(t, allocs, float64(2))
}

func TestMetricsPattern_publishesWhenEnabled(t *testing.T) {
	t.Setenv(PublishEnvVar, "true")

	id := hardeningMetricCounter.Add(1)
	subject := fmt.Sprintf("published-%d", id)

	s := NewStringWithPattern("unit", subject, status.Name)
	i := NewIntWithPattern("unit", subject, status.Done)
	i.Add(2)

	assert.Same(t, s, expvar.Get(fmt.Sprintf("%s.unit.%s.%s", Name, subject, status.Name)))
	assert.Same(t, i, expvar.Get(fmt.Sprintf("%s.unit.%s.%s.%s", Name, subject, status.Done, DefaultMetricCounterLabel)))
	assert.Equal(t, int64(2), i.Value())
}
