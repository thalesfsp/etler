package etler_test

import (
	"context"
	"testing"

	"github.com/thalesfsp/etler/v5/converter"
	"github.com/thalesfsp/etler/v5/converters/passthru"
	"github.com/thalesfsp/etler/v5/internal/logging"
	"github.com/thalesfsp/etler/v5/internal/shared"
	"github.com/thalesfsp/etler/v5/pipeline"
	"github.com/thalesfsp/etler/v5/processor"
	"github.com/thalesfsp/etler/v5/stage"
	"github.com/thalesfsp/etler/v5/task"
)

type benchIDRow struct {
	ID   string
	Name string
}

var benchExtractIDResult string

func BenchmarkPipeline_Run_1Item_Default(b *testing.B) {
	b.ReportAllocs()

	ctx := context.Background()
	p, err := pipeline.New(
		"bench-pipe-1item-default",
		"default 1 item",
		false,
		newBenchmarkStage(b, "bench-stage-1item-default"),
	)
	if err != nil {
		b.Fatal(err)
	}

	item := []int{1}
	var res []task.Task[int, int]

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		res, err = p.Run(ctx, item)
		if err != nil {
			b.Fatal(err)
		}
	}
	b.StopTimer()

	benchmarkPipelineResult = res
}

func BenchmarkPipeline_Run_1Item_ConcurrentSilent(b *testing.B) {
	b.ReportAllocs()

	ctx := context.Background()
	silent := logging.NewSilentLogger("bench-pipe-1item-silent")

	proc, err := processor.New(
		"bench-1item-silent-proc",
		"inc",
		func(_ context.Context, in []int) ([]int, error) {
			return []int{in[0] + 1}, nil
		},
		processor.WithLogger[int](silent),
	)
	if err != nil {
		b.Fatal(err)
	}

	conv, err := passthru.New[int](converter.WithLogger[int, int](silent))
	if err != nil {
		b.Fatal(err)
	}

	stg, err := stage.NewWithOptions(
		"bench-1item-silent-stage",
		"stage",
		conv,
		[]processor.IProcessor[int]{proc},
		stage.WithLogger[int, int](silent),
	)
	if err != nil {
		b.Fatal(err)
	}

	p, err := pipeline.NewWithOptions(
		"bench-pipe-1item-silent",
		"silent concurrent 1 item",
		false,
		[]stage.IStage[int, int]{stg},
		pipeline.WithLogger[int, int](silent),
		pipeline.WithConcurrentRuns[int, int](true),
		pipeline.WithRetainFinalTaskOnly[int, int](true),
	)
	if err != nil {
		b.Fatal(err)
	}

	item := []int{1}
	var res []task.Task[int, int]

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		res, err = p.Run(ctx, item)
		if err != nil {
			b.Fatal(err)
		}
	}
	b.StopTimer()

	benchmarkPipelineResult = res
}

func BenchmarkPipeline_Run_Parallel(b *testing.B) {
	b.ReportAllocs()

	silent := logging.NewSilentLogger("bench-pipe-parallel")

	proc, err := processor.New(
		"bench-parallel-proc",
		"inc",
		func(_ context.Context, in []int) ([]int, error) {
			return []int{in[0] + 1}, nil
		},
		processor.WithLogger[int](silent),
	)
	if err != nil {
		b.Fatal(err)
	}

	conv, err := passthru.New[int](converter.WithLogger[int, int](silent))
	if err != nil {
		b.Fatal(err)
	}

	stg, err := stage.NewWithOptions(
		"bench-parallel-stage",
		"stage",
		conv,
		[]processor.IProcessor[int]{proc},
		stage.WithLogger[int, int](silent),
	)
	if err != nil {
		b.Fatal(err)
	}

	p, err := pipeline.NewWithOptions(
		"bench-pipe-parallel",
		"parallel concurrent runs",
		false,
		[]stage.IStage[int, int]{stg},
		pipeline.WithLogger[int, int](silent),
		pipeline.WithConcurrentRuns[int, int](true),
		pipeline.WithRetainFinalTaskOnly[int, int](true),
	)
	if err != nil {
		b.Fatal(err)
	}

	ctx := context.Background()

	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		item := []int{1}
		for pb.Next() {
			res, runErr := p.Run(ctx, item)
			if runErr != nil {
				b.Fatal(runErr)
			}
			_ = res
		}
	})
}

func BenchmarkExtractID(b *testing.B) {
	b.ReportAllocs()

	row := benchIDRow{ID: "id-12345", Name: "alice"}
	var got string

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		got = shared.ExtractID(row, "")
	}
	b.StopTimer()

	benchExtractIDResult = got
}
