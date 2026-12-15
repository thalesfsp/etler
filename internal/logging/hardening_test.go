package logging

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/thalesfsp/sypl/v2"
	"github.com/thalesfsp/sypl/v2/level"
	"github.com/thalesfsp/sypl/v2/shared"
)

func TestNewSilentLogger_andAdmits(t *testing.T) {
	t.Run("positive silent logger gates debug even when env overrides are set", func(t *testing.T) {
		t.Setenv(shared.LevelEnvVar, "trace")
		t.Setenv(shared.FilterEnvVar, "silent-test")

		l := NewSilentLogger("silent-test")
		assert.True(t, l.FastGateEnabled())
		assert.True(t, l.FastGateIgnoreEnv())
		assert.False(t, Admits(l, level.Debug))
		assert.False(t, Admits(l, level.Error))
	})

	t.Run("negative fatal is never gated and default logger still honors env", func(t *testing.T) {
		t.Setenv(shared.LevelEnvVar, "trace")

		silent := NewSilentLogger("silent-fatal")
		assert.True(t, Admits(silent, level.Fatal))

		defaultLogger := sypl.NewDefault("default-env", level.None)
		assert.False(t, defaultLogger.FastGateIgnoreEnv())
		assert.True(t, Admits(defaultLogger, level.Debug))
	})
}
