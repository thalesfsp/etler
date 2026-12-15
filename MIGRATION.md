# Migrating from v4 to v5

This guide covers the breaking changes between `v4.1.1` and `v5.0.0`.

## 1. Module path bump to `/v5`

Update your `go.mod` and Go imports from `github.com/thalesfsp/etler/v4` to
`github.com/thalesfsp/etler/v5`:

```sh
go get github.com/thalesfsp/etler/v5
```

## 2. `dal/v2` -> `dal/v4`

`converters/storage` and `processors/storage` now accept
`github.com/thalesfsp/dal/v4/storage.IStorage`. Update callers constructing DAL
backends (such as `memory`, `file`, `postgres`, `sqlite`, etc.) to `dal/v4` (see
`dal`'s `MIGRATION.md` for nested backend module paths like
`github.com/thalesfsp/dal/postgres/v4`).

## 3. Opt-in Elastic APM (`elasticapm/v5`)

The core `github.com/thalesfsp/etler/v5` module no longer links
`go.elastic.co/apm`. Execution spans and error reporting call the
dependency-free `github.com/thalesfsp/etler/v5/tracing` hook, which defaults to
a no-op tracer.

To enable Elastic APM tracing, import the opt-in nested module once at startup:

```go
import "github.com/thalesfsp/etler/elasticapm/v5"

func main() {
	elasticapm.Enable() // uses apm.DefaultTracer
	// ...
}
```

Or pass a custom `*apm.Tracer` via `tracing.Set(elasticapm.New(myTracer))`.
