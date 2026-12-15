package shared

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"reflect"
	"strconv"
	"strings"
	"sync"

	"github.com/google/uuid"
	"github.com/thalesfsp/customerror/v2"
	"github.com/thalesfsp/etler/v5/internal/customapm"
	"github.com/thalesfsp/status"
	"github.com/thalesfsp/sypl/v2"
)

// GenerateIDBasedOnContent returns the lowercase SHA-256 hex digest of ct after
// trimming leading and trailing form feeds, tabs, carriage returns, newlines,
// and spaces. Equal normalized content produces the same ID.
func GenerateIDBasedOnContent(ct string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Trim(ct, "\f\t\r\n "))))
}

// GenerateUUID returns a random RFC 4122 UUID string.
func GenerateUUID() string {
	return uuid.New().String()
}

// IsNil reports whether value is nil or holds a nil value in an interface.
func IsNil(value any) bool {
	if value == nil {
		return true
	}

	reflected := reflect.ValueOf(value)

	switch reflected.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return reflected.IsNil()
	default:
		return false
	}
}

// Flatten2D concatenates the inner slices in order. It returns nil when data
// contains no elements.
func Flatten2D[T any](data [][]T) []T {
	total := 0
	for _, outer := range data {
		total += len(outer)
	}

	if total == 0 {
		return nil
	}

	result := make([]T, 0, total)
	for _, outer := range data {
		result = append(result, outer...)
	}

	return result
}

// ExtractID returns an ID from an exported field of t. It matches idFieldName
// case-insensitively when provided; otherwise it matches ID case-insensitively.
// Top-level fields take precedence over fields in exported anonymous structs.
//
// NOTE: String, int, int8, int16, int32, int64, uint, uint8, uint16, uint32,
// and uint64 values are supported after pointer and interface dereferencing.
// Nil pointers, whitespace-only strings, uintptr, fmt.Stringer-only values, and
// all other kinds are treated as absent.
func ExtractID[T any](t T, idFieldName string) string {
	return extractIDRoot(reflect.ValueOf(t), idFieldName)
}

type extractIDPointer struct {
	address uintptr
	typ     reflect.Type
}

type extractIDCacheKey struct {
	typ       reflect.Type
	fieldName string
}

type extractIDCachePlan struct {
	dynamic  bool
	topLevel bool
	paths    [][]int
}

var extractIDFieldCache sync.Map

func extractIDRoot(v reflect.Value, idFieldName string) string {
	var (
		visited     map[extractIDPointer]struct{}
		firstPtr    extractIDPointer
		hasFirstPtr bool
	)

	for v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface {
		if v.IsNil() {
			return ""
		}

		if v.Kind() == reflect.Pointer {
			pointer := extractIDPointer{
				address: v.Pointer(),
				typ:     v.Type(),
			}
			if !hasFirstPtr {
				firstPtr = pointer
				hasFirstPtr = true
			} else {
				if visited == nil {
					visited = map[extractIDPointer]struct{}{firstPtr: {}}
				}

				if _, ok := visited[pointer]; ok {
					return ""
				}

				visited[pointer] = struct{}{}
			}
		}

		v = v.Elem()
	}

	if !v.IsValid() || v.Kind() != reflect.Struct {
		return ""
	}

	tType := v.Type()
	plan := loadOrBuildExtractIDPlan(tType, idFieldName)

	if plan.topLevel {
		return extractIDValue(v.Field(plan.paths[0][0]))
	}

	if !plan.dynamic {
		for _, path := range plan.paths {
			if id := extractIDValue(fieldByIndex(v, path)); id != "" {
				return id
			}
		}

		return ""
	}

	if visited == nil {
		visited = make(map[extractIDPointer]struct{})
		if hasFirstPtr {
			visited[firstPtr] = struct{}{}
		}
	}

	return extractID(v, idFieldName, visited)
}

func loadOrBuildExtractIDPlan(tType reflect.Type, idFieldName string) extractIDCachePlan {
	key := extractIDCacheKey{typ: tType, fieldName: idFieldName}
	if cached, ok := extractIDFieldCache.Load(key); ok {
		return cached.(extractIDCachePlan)
	}

	plan := buildExtractIDPlan(tType, idFieldName)
	actual, _ := extractIDFieldCache.LoadOrStore(key, plan)

	return actual.(extractIDCachePlan)
}

func matchesIDFieldName(name, idFieldName string) bool {
	if idFieldName != "" {
		return strings.EqualFold(name, idFieldName)
	}

	return strings.EqualFold(name, "ID") || strings.EqualFold(name, "Id")
}

func buildExtractIDPlan(tType reflect.Type, idFieldName string) extractIDCachePlan {
	for i := 0; i < tType.NumField(); i++ {
		field := tType.Field(i)
		if !field.IsExported() {
			continue
		}

		if matchesIDFieldName(field.Name, idFieldName) {
			return extractIDCachePlan{
				topLevel: true,
				paths:    [][]int{{i}},
			}
		}
	}

	var paths [][]int

	for i := 0; i < tType.NumField(); i++ {
		field := tType.Field(i)
		if !field.Anonymous || !field.IsExported() {
			continue
		}

		kind := field.Type.Kind()
		if kind == reflect.Pointer || kind == reflect.Interface {
			return extractIDCachePlan{dynamic: true}
		}

		if kind != reflect.Struct {
			continue
		}

		subPlan := buildExtractIDPlan(field.Type, idFieldName)
		if subPlan.dynamic {
			return extractIDCachePlan{dynamic: true}
		}

		for _, subPath := range subPlan.paths {
			path := make([]int, 1+len(subPath))
			path[0] = i
			copy(path[1:], subPath)
			paths = append(paths, path)
		}
	}

	return extractIDCachePlan{paths: paths}
}

func fieldByIndex(v reflect.Value, index []int) reflect.Value {
	if len(index) == 1 {
		return v.Field(index[0])
	}

	return v.FieldByIndex(index)
}

func extractID(v reflect.Value, idFieldName string, visited map[extractIDPointer]struct{}) string {
	// Unwrap pointers and interfaces alike: an embedded interface field holds
	// its value indirectly, and the traversal has to reach the concrete struct
	// behind it. Pointers are recorded so a cycle terminates instead of
	// recursing until the stack overflows.
	for v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface {
		if v.IsNil() {
			return ""
		}

		if v.Kind() == reflect.Pointer {
			pointer := extractIDPointer{
				address: v.Pointer(),
				typ:     v.Type(),
			}
			if _, ok := visited[pointer]; ok {
				return ""
			}

			visited[pointer] = struct{}{}
		}

		v = v.Elem()
	}

	// Nil pointers dereference to an invalid value, and only structs have
	// fields — anything else has no ID to extract.
	if !v.IsValid() || v.Kind() != reflect.Struct {
		return ""
	}

	tType := v.Type()

	for i := 0; i < tType.NumField(); i++ {
		field := tType.Field(i)

		// Unexported fields can't be read via Interface() — skip them.
		if !field.IsExported() {
			continue
		}

		if idFieldName != "" {
			if strings.EqualFold(field.Name, idFieldName) {
				return extractIDValue(v.Field(i))
			}
		} else if strings.EqualFold(field.Name, "ID") || strings.EqualFold(field.Name, "Id") {
			return extractIDValue(v.Field(i))
		}
	}

	for i := 0; i < tType.NumField(); i++ {
		field := tType.Field(i)
		if field.Anonymous && field.IsExported() {
			if id := extractID(v.Field(i), idFieldName, visited); id != "" {
				return id
			}
		}
	}

	return ""
}

func extractIDValue(v reflect.Value) string {
	var (
		visited     map[extractIDPointer]struct{}
		firstPtr    extractIDPointer
		hasFirstPtr bool
	)

	for v.IsValid() && (v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface) {
		if v.IsNil() {
			return ""
		}

		if v.Kind() == reflect.Pointer {
			pointer := extractIDPointer{
				address: v.Pointer(),
				typ:     v.Type(),
			}
			if !hasFirstPtr {
				firstPtr = pointer
				hasFirstPtr = true
			} else {
				if visited == nil {
					visited = map[extractIDPointer]struct{}{firstPtr: {}}
				}

				if _, ok := visited[pointer]; ok {
					return ""
				}

				visited[pointer] = struct{}{}
			}
		}

		v = v.Elem()
	}

	if !v.IsValid() || !v.CanInterface() {
		return ""
	}

	switch v.Kind() {
	case reflect.String:
		return nonEmptyID(v.String())
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return strconv.FormatInt(v.Int(), 10)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return strconv.FormatUint(v.Uint(), 10)
	default:
		return ""
	}
}

func nonEmptyID(id string) string {
	if strings.TrimSpace(id) == "" {
		return ""
	}

	return id
}

// Unmarshal decodes JSON data into v and wraps decoding errors.
func Unmarshal(data []byte, v any) error {
	if err := json.Unmarshal(data, v); err != nil {
		return customerror.NewFailedToError("to unmarshal",
			customerror.WithError(err),
		)
	}

	return nil
}

// Marshal encodes v as JSON and wraps encoding errors.
func Marshal(v any) ([]byte, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, customerror.NewFailedToError("to marshal",
			customerror.WithError(err),
		)
	}

	return data, nil
}

// Decode reads one JSON value from r into v and wraps decoding errors.
func Decode(r io.Reader, v any) error {
	if err := json.NewDecoder(r).Decode(v); err != nil {
		return customerror.NewFailedToError("decode",
			customerror.WithError(err),
		)
	}

	return nil
}

// Encode writes v as JSON followed by a newline and wraps encoding errors.
func Encode(w io.Writer, v any) error {
	if err := json.NewEncoder(w).Encode(v); err != nil {
		return customerror.NewFailedToError("encode",
			customerror.WithError(err),
		)
	}

	return nil
}

// ReadAll reads r to EOF and wraps read errors.
func ReadAll(r io.Reader) ([]byte, error) {
	b, err := io.ReadAll(r)
	if err != nil {
		return nil, customerror.NewFailedToError("read response body", customerror.WithError(err))
	}

	return b, nil
}

type statelessRunCtxKey struct{}

// ContextWithStatelessRun returns a copy of ctx marking runs as stateless so
// shared mutable run metrics (status, progress, duration) are not updated.
func ContextWithStatelessRun(ctx context.Context) context.Context {
	return context.WithValue(ctx, statelessRunCtxKey{}, true)
}

// StatelessRunFromCtx reports whether ctx marks runs as stateless.
func StatelessRunFromCtx(ctx context.Context) bool {
	if ctx == nil {
		return false
	}

	v, _ := ctx.Value(statelessRunCtxKey{}).(bool)

	return v
}

// OnErrorHandler marks an entity failed, records and logs err, and returns the
// wrapped error.
func OnErrorHandler(
	tracedContext context.Context,
	iMetric IMetrics,
	l sypl.ISypl,
	err error,
	message, t, name string,
) error {
	// Observability: update the processor status, logging, metrics.
	if !StatelessRunFromCtx(tracedContext) {
		iMetric.GetStatus().Set(status.Failed.String())
	}

	return customapm.TraceError(
		tracedContext,
		customerror.NewFailedToError(
			message,
			customerror.WithError(err),
			customerror.WithField(t, name),
		),
		l,
		iMetric.GetCounterFailed(),
	)
}
