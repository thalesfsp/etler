package pipeline

import (
	"context"
	"expvar"
	"fmt"
	"reflect"
	"sync"
	"time"

	"github.com/thalesfsp/concurrentloop"
	"github.com/thalesfsp/customerror/v2"
	"github.com/thalesfsp/etler/v5/internal/customapm"
	"github.com/thalesfsp/etler/v5/internal/logging"
	"github.com/thalesfsp/etler/v5/internal/metrics"
	"github.com/thalesfsp/etler/v5/internal/shared"
	"github.com/thalesfsp/etler/v5/stage"
	"github.com/thalesfsp/etler/v5/task"
	"github.com/thalesfsp/status"
	"github.com/thalesfsp/sypl/v2"
	"github.com/thalesfsp/sypl/v2/level"
	"github.com/thalesfsp/validation"
)

//////
// Consts, vars and types.
//////

// Type identifies pipeline entities.
const Type = "pipeline"

// Pipeline runs a configured sequence of stages and records lifecycle metrics.
// Concurrent Run calls are serialized. Shared observability updates in place:
// status changes before task validation, progress resets after validation, and
// duration is replaced before a successful completion callback or as an error
// returns. Completion callbacks run after serialized execution is released and
// may overlap.
type Pipeline[ProcessedData any, ConvertedOut any] struct {
	// ConcurrentStage determines whether all stages receive the original task
	// concurrently or each stage receives the preceding stage's output.
	ConcurrentStage bool `json:"concurrentStage"`

	// Logger records pipeline lifecycle events.
	Logger sypl.ISypl `json:"-" validate:"required"`

	// Description describes the pipeline.
	Description string `json:"description"`

	// Name identifies the pipeline.
	Name string `json:"name" validate:"required"`

	// onFinished is called after a pipeline succeeds.
	onFinished OnFinished[ProcessedData, ConvertedOut] `json:"-"`

	// Stages contains the stages run by the pipeline, in declaration order.
	Stages []stage.IStage[ProcessedData, ConvertedOut] `json:"stages" validate:"required,gt=0"`

	// Lifecycle and progress metrics.
	CounterCreated *expvar.Int `json:"counterCreated"`
	CounterRunning *expvar.Int `json:"counterRunning"`
	CounterFailed  *expvar.Int `json:"counterFailed"`
	CounterDone    *expvar.Int `json:"counterDone"`

	CreatedAt       time.Time      `json:"createdAt"`
	Duration        *expvar.Int    `json:"duration"`
	Progress        *expvar.Int    `json:"progress"`
	ProgressPercent *expvar.String `json:"progressPercent"`
	Status          *expvar.String `json:"status"`

	// mu guards onFinished, concurrentRuns, retainFinalTaskOnly, and errorSanitizer.
	mu sync.RWMutex

	concurrentRuns      bool
	retainFinalTaskOnly bool
	errorSanitizer      func(error) error

	// runMu serializes Run calls so configured stages never overlap.
	runMu sync.Mutex

	// pause is this pipeline's pause controller. Pausing one pipeline does
	// not affect any other.
	pause *shared.PauseController
	// pauseMu guards pause controller transitions.
	pauseMu sync.Mutex
}

//////
// Methods.
//////

// GetDescription returns the `Description` of the pipeline.
func (p *Pipeline[ProcessedData, ConvertedOut]) GetDescription() string {
	return p.Description
}

// GetLogger returns the `Logger` of the pipeline.
func (p *Pipeline[ProcessedData, ConvertedOut]) GetLogger() sypl.ISypl {
	return p.Logger
}

// GetName returns the `Name` of the pipeline.
func (p *Pipeline[ProcessedData, ConvertedOut]) GetName() string {
	return p.Name
}

// GetCounterCreated returns the pipeline's created counter.
func (p *Pipeline[ProcessedData, ConvertedOut]) GetCounterCreated() *expvar.Int {
	return p.CounterCreated
}

// GetCounterRunning returns the pipeline's running counter.
func (p *Pipeline[ProcessedData, ConvertedOut]) GetCounterRunning() *expvar.Int {
	return p.CounterRunning
}

// GetCounterFailed returns the pipeline's failed counter.
func (p *Pipeline[ProcessedData, ConvertedOut]) GetCounterFailed() *expvar.Int {
	return p.CounterFailed
}

// GetCounterDone returns the pipeline's done counter.
func (p *Pipeline[ProcessedData, ConvertedOut]) GetCounterDone() *expvar.Int {
	return p.CounterDone
}

// GetStatus returns the run's lifecycle status. Pause state is independent and
// is reported by GetPaused; GetStatus never returns paused.
func (p *Pipeline[ProcessedData, ConvertedOut]) GetStatus() *expvar.String {
	return p.Status
}

// setStatus publishes a run lifecycle transition immediately.
func (p *Pipeline[ProcessedData, ConvertedOut]) setStatus(next status.Status) {
	p.GetStatus().Set(next.String())
}

// onError updates pipeline failure observability.
func (p *Pipeline[ProcessedData, ConvertedOut]) onError(
	tracedContext context.Context,
	err error,
	message string,
) error {
	if !shared.StatelessRunFromCtx(tracedContext) {
		p.setStatus(status.Failed)
	}

	return customapm.TraceError(
		tracedContext,
		customerror.NewFailedToError(
			message,
			customerror.WithError(err),
			customerror.WithField(Type, p.GetName()),
		),
		p.GetLogger(),
		p.GetCounterFailed(),
	)
}

// GetPaused returns this pipeline controller's pause state. It is the only
// source of pause state; lifecycle status is reported separately by GetStatus.
func (p *Pipeline[ProcessedData, ConvertedOut]) GetPaused() status.Status {
	p.pauseMu.Lock()
	defer p.pauseMu.Unlock()

	if p.pause.Paused() {
		return status.Paused
	}

	return status.Runnning
}

// SetPause changes only this pipeline controller's pause state. It never
// changes the run lifecycle status reported by GetStatus. Processors pause
// before their next execution and resume immediately on unpause.
func (p *Pipeline[ProcessedData, ConvertedOut]) SetPause(state bool) {
	p.pauseMu.Lock()
	defer p.pauseMu.Unlock()

	if state {
		if p.pause.Paused() {
			return
		}

		p.pause.Pause()

		return
	}

	if p.pause.Paused() {
		p.pause.Resume()
	}
}

// GetOnFinished returns the `OnFinished` function.
func (p *Pipeline[ProcessedData, ConvertedOut]) GetOnFinished() OnFinished[ProcessedData, ConvertedOut] {
	p.mu.RLock()
	defer p.mu.RUnlock()

	return p.onFinished
}

// SetOnFinished sets the `OnFinished` function.
func (p *Pipeline[ProcessedData, ConvertedOut]) SetOnFinished(onFinished OnFinished[ProcessedData, ConvertedOut]) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.onFinished = onFinished
}

// GetConcurrentRuns reports whether Run allows concurrent overlapping calls
// without acquiring runMu or mutating shared single-run observability fields.
func (p *Pipeline[ProcessedData, ConvertedOut]) GetConcurrentRuns() bool {
	p.mu.RLock()
	defer p.mu.RUnlock()

	return p.concurrentRuns
}

// SetConcurrentRuns enables or disables concurrent overlapping Run calls.
func (p *Pipeline[ProcessedData, ConvertedOut]) SetConcurrentRuns(enabled bool) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.concurrentRuns = enabled
}

// GetRetainFinalTaskOnly reports whether sequential Run returns only the final
// stage's task.
func (p *Pipeline[ProcessedData, ConvertedOut]) GetRetainFinalTaskOnly() bool {
	p.mu.RLock()
	defer p.mu.RUnlock()

	return p.retainFinalTaskOnly
}

// SetRetainFinalTaskOnly configures whether sequential Run retains only the
// final stage's task.
func (p *Pipeline[ProcessedData, ConvertedOut]) SetRetainFinalTaskOnly(enabled bool) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.retainFinalTaskOnly = enabled
}

// GetErrorSanitizer returns the configured error sanitizer, or nil when absent.
func (p *Pipeline[ProcessedData, ConvertedOut]) GetErrorSanitizer() func(error) error {
	p.mu.RLock()
	defer p.mu.RUnlock()

	return p.errorSanitizer
}

// SetErrorSanitizer sets the error sanitizer attached to traced run contexts.
func (p *Pipeline[ProcessedData, ConvertedOut]) SetErrorSanitizer(fn func(error) error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.errorSanitizer = fn
}

// GetType returns the entity type.
func (p *Pipeline[ProcessedData, ConvertedOut]) GetType() string {
	return Type
}

// GetCreatedAt returns the created at time.
func (p *Pipeline[ProcessedData, ConvertedOut]) GetCreatedAt() time.Time {
	return p.CreatedAt
}

// GetDuration returns the pipeline's most recent run duration in milliseconds.
func (p *Pipeline[ProcessedData, ConvertedOut]) GetDuration() *expvar.Int {
	return p.Duration
}

// GetMetrics returns a snapshot of the pipeline's lifecycle metrics as strings.
func (p *Pipeline[ProcessedData, ConvertedOut]) GetMetrics() map[string]string {
	return map[string]string{
		"createdAt":      p.GetCreatedAt().String(),
		"counterCreated": p.GetCounterCreated().String(),
		"counterDone":    p.GetCounterDone().String(),
		"counterFailed":  p.GetCounterFailed().String(),
		"counterRunning": p.GetCounterRunning().String(),
		"duration":       p.GetDuration().String(),
		"status":         p.GetStatus().String(),
	}
}

// updateCompletionObservability marks a run done, records its duration, and
// logs its metrics.
func (p *Pipeline[ProcessedData, ConvertedOut]) updateCompletionObservability(
	now time.Time,
	stateless bool,
) {
	//////
	// Observability: tracing, metrics, status, logging, etc.
	//////

	if !stateless {
		p.setStatus(status.Done)
	}

	p.GetCounterDone().Add(1)

	duration := time.Since(now).Milliseconds()
	if !stateless {
		p.GetDuration().Set(duration)
	}

	if logging.Admits(p.GetLogger(), level.Debug) {
		durationStr := p.GetDuration().String()
		statusStr := p.GetStatus().String()
		if stateless {
			durationStr = fmt.Sprintf("%d", duration)
			statusStr = status.Done.String()
		}

		p.GetLogger().PrintWithOptions(
			level.Debug,
			status.Done.String(),
			sypl.WithField("createdAt", p.GetCreatedAt().String()),
			sypl.WithField("counterCreated", p.GetCounterCreated().String()),
			sypl.WithField("counterDone", p.GetCounterDone().String()),
			sypl.WithField("counterFailed", p.GetCounterFailed().String()),
			sypl.WithField("counterRunning", p.GetCounterRunning().String()),
			sypl.WithField("duration", durationStr),
			sypl.WithField("progress", p.GetProgress().String()),
			sypl.WithField("progressPercent", p.GetProgressPercent().String()),
			sypl.WithField("status", statusStr),
		)
	}
}

// runOnFinished invokes the current completion callback after serialized run
// state has been released.
func (p *Pipeline[ProcessedData, ConvertedOut]) runOnFinished(
	ctx context.Context,
	originalTask task.Task[ProcessedData, ConvertedOut],
	tasksOut []task.Task[ProcessedData, ConvertedOut],
) {
	onFinished := p.GetOnFinished()
	if onFinished != nil {
		onFinished(ctx, p, originalTask, tasksOut)
	}
}

// GetProgress returns the number of stages completed in the current or most
// recent run.
func (p *Pipeline[ProcessedData, ConvertedOut]) GetProgress() *expvar.Int {
	return p.Progress
}

// GetProgressPercent returns the completed-stage percentage.
func (p *Pipeline[ProcessedData, ConvertedOut]) GetProgressPercent() *expvar.String {
	return p.ProgressPercent
}

// SetProgressPercent recalculates the completed-stage percentage.
func (p *Pipeline[ProcessedData, ConvertedOut]) SetProgressPercent() {
	currentProgress := p.GetProgress().Value()

	totalProgress := len(p.Stages)
	if totalProgress == 0 {
		p.GetProgressPercent().Set("0%")

		return
	}

	percentage := float64(currentProgress) / float64(totalProgress) * 100

	p.GetProgressPercent().Set(fmt.Sprintf("%d%%", int(percentage)))
}

// Run executes the pipeline. Sequential mode feeds each stage's full task into
// the next; concurrent mode gives every stage the original task. Both modes
// return one task per stage in stage order. Concurrent calls on one pipeline
// are serialized. Status changes before task validation, progress resets after
// validation, and duration is replaced before a successful completion callback
// or as an error returns. Completion callbacks run after serialization is
// released and must be concurrency-safe. Separate instances run independently
// unless their configured stages share component instances or published
// metrics.
func (p *Pipeline[ProcessedData, ConvertedOut]) Run(ctx context.Context, processingData []ProcessedData) ([]task.Task[ProcessedData, ConvertedOut], error) {
	concurrentRuns := p.GetConcurrentRuns()
	runLocked := false
	if !concurrentRuns {
		p.runMu.Lock()
		runLocked = true

		defer func() {
			if runLocked {
				p.runMu.Unlock()
			}
		}()
	}

	//////
	// Observability: tracing, metrics, status, logging, etc.
	//////

	tracedContext, ender := customapm.Trace(
		ctx,
		Type,
		p.GetName(),
		status.Runnning,
		p.GetLogger(),
		p.CounterRunning,
	)
	defer ender.End()

	if sanitizer := p.GetErrorSanitizer(); sanitizer != nil {
		tracedContext = customapm.ContextWithErrorSanitizer(tracedContext, sanitizer)
	}

	if concurrentRuns {
		tracedContext = shared.ContextWithStatelessRun(tracedContext)
	}

	now := time.Now()
	durationSet := false

	defer func() {
		if !durationSet && !concurrentRuns {
			p.GetDuration().Set(time.Since(now).Milliseconds())
		}
	}()

	// Make this pipeline's pause controller visible to its processors.
	tracedContext = shared.ContextWithPause(tracedContext, p.pause)

	// Publish the run lifecycle transition before task validation so every
	// attempt agrees with the running trace and counter already recorded.
	if !concurrentRuns {
		p.setStatus(status.Runnning)
	}

	if logging.Admits(p.GetLogger(), level.Trace) {
		p.GetLogger().PrintlnWithOptions(level.Trace, status.Runnning.String())
	}

	if err := tracedContext.Err(); err != nil {
		return nil, p.onError(tracedContext, err, "run stage")
	}

	// Task initialization.
	tsk, err := task.New[ProcessedData, ConvertedOut](processingData)
	if err != nil {
		if !concurrentRuns {
			p.setStatus(status.Failed)
		}

		return nil, customapm.TraceError(
			tracedContext,
			err,
			p.GetLogger(),
			p.GetCounterFailed(),
		)
	}

	// Progress is relative to the current run.
	if !concurrentRuns {
		p.GetProgress().Set(0)

		p.SetProgressPercent()
	}

	//////
	// Run the pipeline.
	//////

	// Store as reference to be used ProcessedData the OnFinished function.
	originalTask := tsk

	// Store as reference to be used as the input of the next stage.
	retroFeedIn := originalTask

	if p.ConcurrentStage {
		stagesOut, errs := concurrentloop.Map(tracedContext, p.Stages, func(ctx context.Context, s stage.IStage[ProcessedData, ConvertedOut]) (task.Task[ProcessedData, ConvertedOut], error) {
			stageOut, err := s.Run(ctx, originalTask)
			if err != nil {
				// The stage already traced, logged, and counted its own
				// failure. The pipeline-level handling happens once, below,
				// so the failure isn't double counted.
				return task.Task[ProcessedData, ConvertedOut]{}, err
			}

			//////
			// Observability: tracing, metrics, status, logging, etc.
			//////

			if !concurrentRuns {
				// Increment the progress.
				p.GetProgress().Add(1)

				// Set the progress percentage.
				//
				// NOTE: MUST BE after increment the progress, as its internal
				// calculation depends on that.
				p.SetProgressPercent()
			}

			return stageOut, nil
		},
			concurrentloop.WithRemoveZeroValues(false),
			concurrentloop.WithWaitOnCancel(true),
			concurrentloop.WithFailFast(true),
			concurrentloop.WithRedactItemInError(true),
		)
		if errs != nil {
			//////
			// Observability: tracing, metrics, status, logging, etc.
			//////

			return nil, p.onError(tracedContext, errs, "run stage")
		}

		//////
		// Observability: tracing, metrics, status, logging, etc.
		//////

		// Recompute the final percentage once: the per-stage goroutines'
		// read-format-set sequences can interleave and leave a stale value.
		if !concurrentRuns {
			p.SetProgressPercent()
		}

		p.updateCompletionObservability(now, concurrentRuns)
		durationSet = true

		if runLocked {
			p.runMu.Unlock()
			runLocked = false
		}

		p.runOnFinished(ctx, originalTask, stagesOut)

		return stagesOut, nil
	}

	// Iterate through the stages, passing the output of each stage
	// as the input of the next stage. Each stage's full task (including its
	// converted data) is collected and returned — one task per stage, in
	// stage order (or only the final stage's task when RetainFinalTaskOnly is set).
	retainFinalOnly := p.GetRetainFinalTaskOnly()
	var tasksOut []task.Task[ProcessedData, ConvertedOut]
	if !retainFinalOnly {
		tasksOut = make([]task.Task[ProcessedData, ConvertedOut], 0, len(p.Stages))
	}

	for _, s := range p.Stages {
		if err := tracedContext.Err(); err != nil {
			return nil, p.onError(tracedContext, err, "run stage")
		}

		rFI, err := s.Run(tracedContext, retroFeedIn)
		if err != nil {
			//////
			// Observability: tracing, metrics, status, logging, etc.
			//////

			return nil, p.onError(tracedContext, err, "run stage")
		}

		// Update reference to be used as the input of the next stage.
		retroFeedIn = rFI

		if !retainFinalOnly {
			tasksOut = append(tasksOut, rFI)
		}

		//////
		// Observability: tracing, metrics, status, logging, etc.
		//////

		if !concurrentRuns {
			// Increment the progress.
			p.GetProgress().Add(1)

			// Set the progress percentage.
			//
			// NOTE: MUST BE after increment the progress, as its internal calculation
			// depends on that.
			p.SetProgressPercent()
		}
	}

	if retainFinalOnly {
		tasksOut = []task.Task[ProcessedData, ConvertedOut]{retroFeedIn}
	}

	//////
	// Observability: tracing, metrics, status, logging, etc.
	//////

	p.updateCompletionObservability(now, concurrentRuns)
	durationSet = true

	if runLocked {
		p.runMu.Unlock()
		runLocked = false
	}

	p.runOnFinished(ctx, originalTask, tasksOut)

	return tasksOut, nil
}

//////
// Factory.
//////

// New creates a pipeline with at least one stage. concurrentStage selects
// whether stages receive the original task concurrently or run as a chain.
func New[ProcessedData, ConvertedOut any](
	name string,
	description string,
	concurrentStage bool,
	stages ...stage.IStage[ProcessedData, ConvertedOut],
) (IPipeline[ProcessedData, ConvertedOut], error) {
	return NewWithOptions(name, description, concurrentStage, stages)
}

// NewWithOptions creates a pipeline with at least one stage and optional
// configuration functions.
func NewWithOptions[ProcessedData, ConvertedOut any](
	name string,
	description string,
	concurrentStage bool,
	stages []stage.IStage[ProcessedData, ConvertedOut],
	opts ...Func[ProcessedData, ConvertedOut],
) (IPipeline[ProcessedData, ConvertedOut], error) {
	// Validate the raw name before constructing metrics because published
	// expvars cannot be removed.
	if err := validation.Validate(struct {
		Name string `validate:"required"`
	}{Name: name}); err != nil {
		return nil, err
	}

	for _, opt := range opts {
		if opt == nil {
			return nil, customerror.NewRequiredError("pipeline option")
		}
	}

	for position, stg := range stages {
		if shared.IsNil(stg) {
			return nil, customerror.NewRequiredError(
				"stage",
				customerror.WithField("position", position),
			)
		}
	}

	base := &Pipeline[ProcessedData, ConvertedOut]{
		ConcurrentStage: concurrentStage,
		Stages:          stages,
		Logger:          logging.Get().New(name).SetTags(Type, name),
		pause:           shared.NewPauseController(),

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

	var p IPipeline[ProcessedData, ConvertedOut] = base

	for _, opt := range opts {
		p = opt(p)
		if p == nil {
			return nil, customerror.NewRequiredError("pipeline option result")
		}

		value := reflect.ValueOf(p)
		switch value.Kind() {
		case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
			if value.IsNil() {
				return nil, customerror.NewRequiredError("pipeline option result")
			}
		}
	}

	if err := validation.Validate(p); err != nil {
		return nil, err
	}

	if err := validateOptionMetrics(p); err != nil {
		return nil, err
	}

	//////
	// Observability: tracing, metrics, status, logging, etc.
	//////

	p.GetStatus().Set(status.Created.String())

	p.GetCounterCreated().Add(1)

	p.GetLogger().PrintlnWithOptions(level.Trace, status.Created.String())

	return p, nil
}

// validateOptionMetrics ensures options retain the metrics dereferenced by
// pipeline lifecycle observability.
func validateOptionMetrics[ProcessedData, ConvertedOut any](p IPipeline[ProcessedData, ConvertedOut]) error {
	switch {
	case p.GetStatus() == nil:
		return customerror.NewRequiredError("pipeline status metric")
	case p.GetCounterCreated() == nil:
		return customerror.NewRequiredError("pipeline created counter")
	case p.GetCounterRunning() == nil:
		return customerror.NewRequiredError("pipeline running counter")
	case p.GetCounterFailed() == nil:
		return customerror.NewRequiredError("pipeline failed counter")
	case p.GetCounterDone() == nil:
		return customerror.NewRequiredError("pipeline done counter")
	case p.GetDuration() == nil:
		return customerror.NewRequiredError("pipeline duration metric")
	case p.GetProgress() == nil:
		return customerror.NewRequiredError("pipeline progress metric")
	case p.GetProgressPercent() == nil:
		return customerror.NewRequiredError("pipeline progressPercent metric")
	default:
		return nil
	}
}
