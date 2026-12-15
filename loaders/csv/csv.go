package csv

import (
	"context"
	"fmt"
	"io"
	"reflect"

	"github.com/thalesfsp/etler/v5/loader"
)

//////
// Consts, vars and types.
//////

// Name identifies the CSV loader.
const Name = "csv"

// CSV loads CSV records from an io.Reader.
type CSV[Out any] struct {
	// ILoader provides the loader lifecycle and execution API.
	loader.ILoader[io.Reader, Out] `json:"loader" validate:"required"`
}

//////
// Factory.
//////

// New creates a CSV loader. Options are applied and validated by loader.New.
func New[Out any](
	opts ...loader.Func[io.Reader, []Out],
) (*CSV[[]Out], error) {
	// Enforces interface implementation.
	var _ loader.ILoader[io.Reader, []Out] = (*CSV[[]Out])(nil)

	rowType := reflect.TypeFor[Out]()
	if rowType.Kind() == reflect.Pointer {
		rowType = rowType.Elem()
	}
	if err := validateCSVOutputType(rowType); err != nil {
		return nil, err
	}

	conv, err := loader.New(
		Name,
		fmt.Sprintf("%s %s", Name, loader.Type),
		func(ctx context.Context, in io.Reader) ([]Out, error) {
			out, err := LoadContext[[]Out](ctx, in)
			if err != nil {
				return nil, err
			}

			return out, nil
		},
		opts...,
	)
	if err != nil {
		return nil, err
	}

	csv := &CSV[[]Out]{
		conv,
	}

	// NOTE: `opts` were already applied by `loader.New` — applying them
	// again here would run each option twice.

	return csv, nil
}
