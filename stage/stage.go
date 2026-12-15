package stage

import (
	"context"
	"errors"
	"expvar"
	"fmt"
	"reflect"
	"sync"
	"time"

	"github.com/thalesfsp/concurrentloop"
	"github.com/thalesfsp/customerror/v2"
	"github.com/thalesfsp/etler/v5/converter"
	"github.com/thalesfsp/etler/v5/internal/customapm"
	"github.com/thalesfsp/etler/v5/internal/logging"
	"github.com/thalesfsp/etler/v5/internal/metrics"
	"github.com/thalesfsp/etler/v5/internal/shared"
	"github.com/thalesfsp/etler/v5/processor"
	"github.com/thalesfsp/etler/v5/task"
	"github.com/thalesfsp/status"
	"github.com/thalesfsp/sypl/v2"
	"github.com/thalesfsp/sypl/v2/level"
	"github.com/thalesfsp/validation"
)

//////
// Consts, vars and types.
//////

// Type identifies stage entities.
const Type = "stage"

// Stage runs processors and converts the resulting items.
type Stage[ProcessingData, ConvertedData any] struct {
	// Description describes the stage.
	Description string `json:"description"`

	// Conversor converts each processed item. It must be safe for concurrent
	// use.
	Conversor converter.IConverter[ProcessingData, ConvertedData] `json:"-" validate:"required"`

	// Logger records stage lifecycle events.
	Logger sypl.ISypl `json:"-" validate:"required"`

	// Name identifies the stage.
	Name string `json:"name" validate:"required"`

	// onFinished is called after a stage succeeds.
	onFinished OnFinished[ProcessingData, ConvertedData] `json:"-"`

	// Processors contains the processors run in declaration order.
	Processors []processor.IProcessor[ProcessingData] `json:"processors" validate:"required,gt=0"`

	// Lifecycle and progress metrics.
	CounterCreated *expvar.Int `json:"counterCreated"`
	CounterDone    *expvar.Int `json:"counterDone"`
	CounterFailed  *expvar.Int `json:"counterFailed"`
	CounterRunning *expvar.Int `json:"counterRunning"`

	CreatedAt       time.Time      `json:"createdAt"`
	Duration        *expvar.Int    `json:"duration"`
	Progress        *expvar.Int    `json:"progress"`
	ProgressPercent *expvar.String `json:"progressPercent"`
	Status          *expvar.String `json:"status"`

	// mu guards onFinished.
	mu sync.RWMutex
}

//////
// Methods.
//////

// GetDescription returns the `Description` of the stage.
func (s *Stage[ProcessingData, ConvertedData]) GetDescription() string {
	return s.Description
}

// GetLogger returns the `Logger` of the stage.
func (s *Stage[ProcessingData, ConvertedData]) GetLogger() sypl.ISypl {
	return s.Logger
}

// GetName returns the `Name` of the stage.
func (s *Stage[ProcessingData, ConvertedData]) GetName() string {
	return s.Name
}

// GetCounterCreated returns the `CounterCreated` of the stage.
func (s *Stage[ProcessingData, ConvertedData]) GetCounterCreated() *expvar.Int {
	return s.CounterCreated
}

// GetCounterRunning returns the `CounterRunning` of the stage.
func (s *Stage[ProcessingData, ConvertedData]) GetCounterRunning() *expvar.Int {
	return s.CounterRunning
}

// GetCounterFailed returns the `CounterFailed` of the stage.
func (s *Stage[ProcessingData, ConvertedData]) GetCounterFailed() *expvar.Int {
	return s.CounterFailed
}

// GetCounterDone returns the `CounterDone` of the stage.
func (s *Stage[ProcessingData, ConvertedData]) GetCounterDone() *expvar.Int {
	return s.CounterDone
}

// GetProgress returns the number of processors completed in the current or
// most recent run.
func (s *Stage[ProcessingData, ConvertedData]) GetProgress() *expvar.Int {
	return s.Progress
}

// GetProgressPercent returns the percentage of processors that completed
// successfully. It does not indicate overall stage success and can be 100%
// when conversion fails after every processor completes.
func (s *Stage[ProcessingData, ConvertedData]) GetProgressPercent() *expvar.String {
	return s.ProgressPercent
}

// SetProgressPercent recalculates the completed-processor percentage.
func (s *Stage[ProcessingData, ConvertedData]) SetProgressPercent() {
	currentProgress := s.GetProgress().Value()

	totalProgress := len(s.Processors)
	if totalProgress == 0 {
		s.GetProgressPercent().Set("0%")

		return
	}

	percentage := float64(currentProgress) / float64(totalProgress) * 100

	s.GetProgressPercent().Set(fmt.Sprintf("%d%%", int(percentage)))
}

// GetStatus returns the `Status` metric.
func (s *Stage[ProcessingData, ConvertedData]) GetStatus() *expvar.String {
	return s.Status
}

// GetOnFinished returns the `OnFinished` function.
func (s *Stage[ProcessingData, ConvertedData]) GetOnFinished() OnFinished[ProcessingData, ConvertedData] {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.onFinished
}

// SetOnFinished sets the `OnFinished` function.
func (s *Stage[ProcessingData, ConvertedData]) SetOnFinished(onFinished OnFinished[ProcessingData, ConvertedData]) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.onFinished = onFinished
}

// GetType returns the entity type.
func (s *Stage[ProcessingData, ConvertedData]) GetType() string {
	return Type
}

// GetCreatedAt returns the created at time.
func (s *Stage[ProcessingData, ConvertedData]) GetCreatedAt() time.Time {
	return s.CreatedAt
}

// GetDuration returns the most recent run duration in milliseconds, excluding
// the completion callback.
func (s *Stage[ProcessingData, ConvertedData]) GetDuration() *expvar.Int {
	return s.Duration
}

// GetMetrics returns a snapshot of the stage's metrics as strings.
func (s *Stage[ProcessingData, ConvertedData]) GetMetrics() map[string]string {
	return map[string]string{
		"createdAt":       s.GetCreatedAt().String(),
		"counterCreated":  s.GetCounterCreated().String(),
		"counterDone":     s.GetCounterDone().String(),
		"counterFailed":   s.GetCounterFailed().String(),
		"counterRunning":  s.GetCounterRunning().String(),
		"duration":        s.GetDuration().String(),
		"progress":        s.GetProgress().String(),
		"progressPercent": s.GetProgressPercent().String(),
		"status":          s.GetStatus().String(),
	}
}

// onError updates stage failure observability.
func (s *Stage[ProcessingData, ConvertedData]) onError(
	tracedContext context.Context,
	err error,
	message string,
	stateless bool,
) error {
	if !stateless {
		s.GetStatus().Set(status.Failed.String())
	}

	return customapm.TraceError(
		tracedContext,
		customerror.NewFailedToError(
			message,
			customerror.WithError(err),
			customerror.WithField(Type, s.GetName()),
		),
		s.GetLogger(),
		s.GetCounterFailed(),
	)
}

// Run visits processors in declaration order, feeds each synchronous output
// into the next processor, converts the resulting items concurrently, and
// returns the updated task. Async processor outputs are not forwarded, but Run
// waits for them and returns their errors. A stage instance must not run
// concurrently with itself unless run in stateless mode; separate instances run
// independently.
func (s *Stage[ProcessingData, ConvertedData]) Run(ctx context.Context, tsk task.Task[ProcessingData, ConvertedData]) (task.Task[ProcessingData, ConvertedData], error) {
	//////
	// Observability: tracing, metrics, status, logging, etc.
	//////

	tracedContext, ender := customapm.Trace(
		ctx,
		Type,
		s.GetName(),
		status.Runnning,
		s.GetLogger(),
		s.CounterRunning,
	)
	defer ender.End()

	stateless := shared.StatelessRunFromCtx(tracedContext)

	now := time.Now()
	durationSet := false

	defer func() {
		if !durationSet && !stateless {
			s.GetDuration().Set(time.Since(now).Milliseconds())
		}
	}()

	// Update the status.
	if !stateless {
		s.GetStatus().Set(status.Runnning.String())
	}

	if logging.Admits(s.GetLogger(), level.Trace) {
		s.GetLogger().PrintlnWithOptions(level.Trace, status.Runnning.String())
	}

	if err := tracedContext.Err(); err != nil {
		return task.Task[ProcessingData, ConvertedData]{}, s.onError(tracedContext, err, "run", stateless)
	}

	// Progress is relative to the current run.
	if !stateless {
		s.GetProgress().Set(0)

		s.SetProgressPercent()
	}

	//////
	// Run stage.
	//////

	// Store as reference to be used in the OnFinished function.
	originalTask := tsk

	// Store as reference to be used as the input of the next processor.
	retroFeedIn := originalTask.ProcessingData

	// Stage-scoped context ensures sibling async processors and conversion cancel
	// fail-fast as soon as any processor or converter fails.
	stageCtx, cancelStage := context.WithCancel(tracedContext)
	defer cancelStage()

	// Async processors are tracked and joined before the stage completes:
	// the stage is not Done while they still run, and their failures fail
	// the stage.
	var (
		asyncWG   sync.WaitGroup
		asyncMu   sync.Mutex
		asyncErrs []error
	)

	// NOTE: It process the data sequentially.
	for _, proc := range s.Processors {
		if err := stageCtx.Err(); err != nil {
			cancelStage()
			asyncWG.Wait()

			if !stateless {
				s.GetStatus().Set(status.Failed.String())
				s.SetProgressPercent()
			}

			asyncErr := errors.Join(asyncErrs...)
			if asyncErr != nil && tracedContext.Err() == nil {
				s.GetCounterFailed().Add(1)

				return task.Task[ProcessingData, ConvertedData]{}, asyncErr
			}

			return task.Task[ProcessingData, ConvertedData]{}, s.onError(
				tracedContext,
				errors.Join(err, asyncErr),
				"run processor",
				stateless,
			)
		}

		async := proc.GetAsync()
		if async {
			// The goroutine gets its own copy of the data as it was at this
			// processor's position in the chain. A slice-header snapshot
			// isn't enough: a later sync processor mutating the slice in
			// place would race with the async read on the shared backing
			// array. Elements holding pointers still share the pointed-to
			// data — processors must not mutate through them.
			asyncIn := make([]ProcessingData, len(retroFeedIn))
			copy(asyncIn, retroFeedIn)

			asyncWG.Add(1)

			go func(p processor.IProcessor[ProcessingData], in []ProcessingData) {
				defer asyncWG.Done()

				// WARN: The output of the processing is not forwarded.
				if _, err := p.Run(stageCtx, in); err != nil {
					asyncMu.Lock()
					asyncErrs = append(asyncErrs, err)
					asyncMu.Unlock()

					cancelStage()

					return
				}

				if !stateless {
					s.GetProgress().Add(1)
				}
			}(proc, asyncIn)

			continue
		} else {
			// Re-use the output of the previous stage as the input of the
			// next stage ensuring that the data is processed sequentially.
			rFI, err := proc.Run(stageCtx, retroFeedIn)
			if err != nil {
				//////
				// Observability: tracing, metrics, status, logging, etc.
				//////

				if !stateless {
					s.GetStatus().Set(status.Failed.String())
				}

				s.GetCounterFailed().Add(1)

				// Cancel sibling async processors fail-fast before waiting.
				cancelStage()

				// No goroutine may outlive the stage — join the async
				// processors before failing.
				asyncWG.Wait()

				if !stateless {
					s.SetProgressPercent()
				}

				// Returns whatever is tsk `out` and the error.
				//
				// Don't need tracing, it's already traced.
				return task.Task[ProcessingData, ConvertedData]{},
					errors.Join(append([]error{err}, asyncErrs...)...)
			}

			// Update the input with the output.
			retroFeedIn = rFI
			if retroFeedIn == nil {
				retroFeedIn = make([]ProcessingData, 0)
			}
		}

		//////
		// Observability: tracing, metrics, status, logging, etc.
		//////

		if !stateless {
			s.GetProgress().Add(1)

			// Set the progress percentage.
			//
			// NOTE: MUST BE after increment the progress, as its internal calculation
			// depends on that.
			s.SetProgressPercent()
		}
	}

	//////
	// Stage's conversor.
	//////

	// NOTE: WithRemoveZeroValues(false) is required. The default would
	// silently drop converted items that happen to be the zero value of
	// `ConvertedData` — data loss.
	convertedData, errs := concurrentloop.Map(
		stageCtx,
		retroFeedIn,
		s.Conversor.Run,
		concurrentloop.WithRemoveZeroValues(false),
		concurrentloop.WithWaitOnCancel(true),
		concurrentloop.WithFailFast(true),
		concurrentloop.WithRedactItemInError(true),
	)
	if errs != nil {
		cancelStage()
	}

	// Join the async processors: the stage is not done while they run, and
	// their failures fail the stage.
	asyncWG.Wait()

	if !stateless {
		s.SetProgressPercent()
	}

	asyncErr := errors.Join(asyncErrs...)

	if errs != nil {
		//////
		// Observability: tracing, metrics, status, logging, etc.
		//////

		if !stateless {
			s.GetStatus().Set(status.Failed.String())
		}

		return task.Task[ProcessingData, ConvertedData]{}, shared.OnErrorHandler(
			tracedContext,
			s,
			s.GetLogger(),
			errors.Join(errs, asyncErr),
			"convert",
			Type,
			s.GetName(),
		)
	}

	if asyncErr != nil {
		//////
		// Observability: tracing, metrics, status, logging, etc.
		//////

		if !stateless {
			s.GetStatus().Set(status.Failed.String())
		}

		s.GetCounterFailed().Add(1)

		// Already traced by the failing processor(s).
		return task.Task[ProcessingData, ConvertedData]{}, asyncErr
	}

	//////
	// Observability: tracing, metrics, status, logging, etc.
	//////

	if !stateless {
		s.GetStatus().Set(status.Done.String())
	}

	s.GetCounterDone().Add(1)

	//////
	// Updates task's data.
	//////

	tsk.ProcessingData = retroFeedIn

	tsk.ConvertedData = convertedData

	// Set duration.
	if !stateless {
		s.GetDuration().Set(time.Since(now).Milliseconds())
	}
	durationSet = true

	onFinished := s.GetOnFinished()
	if onFinished != nil {
		onFinished(ctx, s, originalTask, tsk)
	}

	// Print the stage's status.
	if logging.Admits(s.GetLogger(), level.Debug) {
		s.GetLogger().PrintWithOptions(
			level.Debug,
			status.Done.String(),
			sypl.WithField("createdAt", s.GetCreatedAt().String()),
			sypl.WithField("counterCreated", s.GetCounterCreated().String()),
			sypl.WithField("counterDone", s.GetCounterDone().String()),
			sypl.WithField("counterFailed", s.GetCounterFailed().String()),
			sypl.WithField("counterRunning", s.GetCounterRunning().String()),
			sypl.WithField("duration", s.GetDuration().String()),
			sypl.WithField("progress", s.GetProgress().String()),
			sypl.WithField("progressPercent", s.GetProgressPercent().String()),
			sypl.WithField("status", s.GetStatus().String()),
		)
	}

	return tsk, nil
}

//////
// Factory.
//////

// New creates a stage with a non-nil converter and at least one processor. The
// converter must be safe for concurrent use because Run converts items
// concurrently. Processors must not mutate their input slice or pointed-to
// values.
func New[ProcessingData, ConvertedData any](
	name string,
	description string,
	conversor converter.IConverter[ProcessingData, ConvertedData],
	processors ...processor.IProcessor[ProcessingData],
) (IStage[ProcessingData, ConvertedData], error) {
	return NewWithOptions(name, description, conversor, processors)
}

// NewWithOptions creates a stage with a non-nil converter, at least one
// processor, and optional configuration functions.
func NewWithOptions[ProcessingData, ConvertedData any](
	name string,
	description string,
	conversor converter.IConverter[ProcessingData, ConvertedData],
	processors []processor.IProcessor[ProcessingData],
	opts ...Func[ProcessingData, ConvertedData],
) (IStage[ProcessingData, ConvertedData], error) {
	// Validate the raw name before constructing metrics because published
	// expvars cannot be removed.
	if err := validation.Validate(struct {
		Name string `validate:"required"`
	}{Name: name}); err != nil {
		return nil, err
	}

	for _, opt := range opts {
		if opt == nil {
			return nil, customerror.NewRequiredError("stage option")
		}
	}

	for position, proc := range processors {
		if shared.IsNil(proc) {
			return nil, customerror.NewRequiredError(
				"processor",
				customerror.WithField("position", position),
			)
		}
	}

	base := &Stage[ProcessingData, ConvertedData]{
		Logger:     logging.Get().New(name).SetTags(Type, name),
		Processors: processors,
		Conversor:  conversor,

		CreatedAt:   time.Now(),
		Name:        name,
		Description: description,
	}

	// Validate caller-supplied fields before constructing metrics because
	// published expvars cannot be removed.
	if err := validation.Validate(base); err != nil {
		return nil, err
	}

	base.CounterCreated = metrics.NewIntWithPattern(Type, name, status.Created)
	base.CounterDone = metrics.NewIntWithPattern(Type, name, status.Done)
	base.CounterFailed = metrics.NewIntWithPattern(Type, name, status.Failed)
	base.CounterRunning = metrics.NewIntWithPattern(Type, name, status.Runnning)

	base.Duration = metrics.NewIntWithPattern(Type, name, "duration")
	base.Progress = metrics.NewIntWithPattern(Type, name, "progress")
	base.ProgressPercent = metrics.NewStringWithPattern(Type, name, "progressPercent")
	base.Status = metrics.NewStringWithPattern(Type, name, status.Name)

	var s IStage[ProcessingData, ConvertedData] = base

	for _, opt := range opts {
		s = opt(s)
		if s == nil {
			return nil, customerror.NewRequiredError("stage option result")
		}

		value := reflect.ValueOf(s)
		switch value.Kind() {
		case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
			if value.IsNil() {
				return nil, customerror.NewRequiredError("stage option result")
			}
		}
	}

	if err := validation.Validate(s); err != nil {
		return nil, err
	}

	if err := validateOptionMetrics(s); err != nil {
		return nil, err
	}

	//////
	// Observability: tracing, metrics, status, logging, etc.
	//////

	s.GetStatus().Set(status.Created.String())

	s.GetCounterCreated().Add(1)

	s.GetLogger().PrintlnWithOptions(level.Trace, status.Created.String())

	return s, nil
}

// validateOptionMetrics ensures options retain the metrics dereferenced by
// stage lifecycle observability.
func validateOptionMetrics[ProcessingData, ConvertedData any](s IStage[ProcessingData, ConvertedData]) error {
	switch {
	case s.GetStatus() == nil:
		return customerror.NewRequiredError("stage status metric")
	case s.GetCounterCreated() == nil:
		return customerror.NewRequiredError("stage created counter")
	case s.GetCounterRunning() == nil:
		return customerror.NewRequiredError("stage running counter")
	case s.GetCounterFailed() == nil:
		return customerror.NewRequiredError("stage failed counter")
	case s.GetCounterDone() == nil:
		return customerror.NewRequiredError("stage done counter")
	case s.GetDuration() == nil:
		return customerror.NewRequiredError("stage duration metric")
	case s.GetProgress() == nil:
		return customerror.NewRequiredError("stage progress metric")
	case s.GetProgressPercent() == nil:
		return customerror.NewRequiredError("stage progressPercent metric")
	default:
		return nil
	}
}
