package pipeline

import (
	"context"

	"github.com/thalesfsp/etler/v5/task"
	"github.com/thalesfsp/sypl/v2"
)

//////
// Consts, vars and types.
//////

// Func configures a pipeline and returns the implementation to retain.
type Func[ProcessedData, ConvertedOut any] func(p IPipeline[ProcessedData, ConvertedOut]) IPipeline[ProcessedData, ConvertedOut]

// OnFinished runs after a pipeline succeeds. originalTask is built from the
// input data; tasksOut contains one result per stage in stage order. Callbacks
// run after serialized execution is released, may overlap with a later run's
// callback, and must be safe for concurrent use.
type OnFinished[ProcessedData, ConvertedOut any] func(ctx context.Context, p IPipeline[ProcessedData, ConvertedOut], originalTask task.Task[ProcessedData, ConvertedOut], tasksOut []task.Task[ProcessedData, ConvertedOut])

//////
// Built-ProcessedData options.
//////

// WithOnFinished returns a Func that sets the completion callback.
func WithOnFinished[ProcessedData, ConvertedOut any](onFinished OnFinished[ProcessedData, ConvertedOut]) Func[ProcessedData, ConvertedOut] {
	return func(p IPipeline[ProcessedData, ConvertedOut]) IPipeline[ProcessedData, ConvertedOut] {
		p.SetOnFinished(onFinished)

		return p
	}
}

// WithConcurrentRuns returns a Func that enables or disables concurrent
// overlapping Run calls.
func WithConcurrentRuns[ProcessedData, ConvertedOut any](enabled bool) Func[ProcessedData, ConvertedOut] {
	return func(p IPipeline[ProcessedData, ConvertedOut]) IPipeline[ProcessedData, ConvertedOut] {
		if s, ok := p.(interface{ SetConcurrentRuns(bool) }); ok {
			s.SetConcurrentRuns(enabled)
		}

		return p
	}
}

// WithRetainFinalTaskOnly returns a Func that configures whether sequential Run
// returns only the final stage's task.
func WithRetainFinalTaskOnly[ProcessedData, ConvertedOut any](enabled bool) Func[ProcessedData, ConvertedOut] {
	return func(p IPipeline[ProcessedData, ConvertedOut]) IPipeline[ProcessedData, ConvertedOut] {
		if s, ok := p.(interface{ SetRetainFinalTaskOnly(bool) }); ok {
			s.SetRetainFinalTaskOnly(enabled)
		}

		return p
	}
}

// WithErrorSanitizer returns a Func that sets an error sanitizer attached to
// traced run contexts.
func WithErrorSanitizer[ProcessedData, ConvertedOut any](fn func(error) error) Func[ProcessedData, ConvertedOut] {
	return func(p IPipeline[ProcessedData, ConvertedOut]) IPipeline[ProcessedData, ConvertedOut] {
		if s, ok := p.(interface{ SetErrorSanitizer(func(error) error) }); ok {
			s.SetErrorSanitizer(fn)
		}

		return p
	}
}

// WithLogger returns a Func that sets the pipeline logger.
func WithLogger[ProcessedData, ConvertedOut any](l sypl.ISypl) Func[ProcessedData, ConvertedOut] {
	return func(p IPipeline[ProcessedData, ConvertedOut]) IPipeline[ProcessedData, ConvertedOut] {
		if concrete, ok := p.(*Pipeline[ProcessedData, ConvertedOut]); ok {
			concrete.Logger = l
		}

		return p
	}
}
