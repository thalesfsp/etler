package converter

import (
	"context"

	"github.com/thalesfsp/sypl/v2"
)

//////
// Consts, vars and types.
//////

// Func configures a converter and returns the implementation to retain. An
// option must return a usable implementation; returning one whose embedded
// interface is nil will panic when it is used, as it would anywhere in Go.
type Func[In, Out any] func(p IConverter[In, Out]) IConverter[In, Out]

// OnFinished runs after a conversion succeeds. It may be called concurrently.
type OnFinished[In, Out any] func(ctx context.Context, c IConverter[In, Out], originalIn In, convertedOut Out)

//////
// Built-in options.
//////

// WithOnFinished returns a Func that sets the completion callback.
func WithOnFinished[In, Out any](onFinished OnFinished[In, Out]) Func[In, Out] {
	return func(p IConverter[In, Out]) IConverter[In, Out] {
		p.SetOnFinished(onFinished)

		return p
	}
}

// WithLogger returns a Func that sets the converter logger.
func WithLogger[In, Out any](l sypl.ISypl) Func[In, Out] {
	return func(p IConverter[In, Out]) IConverter[In, Out] {
		if concrete, ok := p.(*Converter[In, Out]); ok {
			concrete.Logger = l
		}

		return p
	}
}
