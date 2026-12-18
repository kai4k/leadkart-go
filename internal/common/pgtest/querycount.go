//go:build integration

package pgtest

import (
	"context"
	"maps"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"
)

// QueryCounter is a pgx tracer counting the sqlc statements a pool runs, by query name (every
// sqlc statement starts with its "-- name: X" line; other statements are counted as ""). Set it
// as the ConnConfig.Tracer of a pool of the test's own, so a test can prove a read or a write is
// a fixed number of statements whatever its size.
type QueryCounter struct {
	mu      sync.Mutex
	names   map[string]int
	rows    map[string]int64
	batches int
}

// NewQueryCounter returns an empty counter.
func NewQueryCounter() *QueryCounter {
	return &QueryCounter{names: map[string]int{}, rows: map[string]int64{}}
}

// TraceQueryStart counts the statement.
func (c *QueryCounter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	name := nameOf(data.SQL)
	c.mu.Lock()
	c.names[name]++
	c.mu.Unlock()
	return context.WithValue(ctx, counterName{}, name)
}

// TraceQueryEnd adds the rows the statement returned to its name's.
func (c *QueryCounter) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if name, ok := ctx.Value(counterName{}).(string); ok {
		c.addRows(name, data.CommandTag.RowsAffected())
	}
}

type counterName struct{}

func (c *QueryCounter) addRows(name string, n int64) {
	c.mu.Lock()
	c.rows[name] += n
	c.mu.Unlock()
}

func nameOf(sql string) string {
	name := ""
	if rest, ok := strings.CutPrefix(sql, "-- name: "); ok {
		name, _, _ = strings.Cut(rest, " ")
	}
	return name
}

// Rows is the rows each statement returned, by query name: for a recursive walk, the steps it took, the index entries it read.
func (c *QueryCounter) Rows() map[string]int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return maps.Clone(c.rows)
}

// TraceBatchStart counts one round trip of statements sent together.
func (c *QueryCounter) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	c.mu.Lock()
	c.batches++
	c.mu.Unlock()
	return ctx
}

// TraceBatchQuery counts a statement of a batch like any other.
func (c *QueryCounter) TraceBatchQuery(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	c.TraceQueryStart(ctx, conn, pgx.TraceQueryStartData{SQL: data.SQL})
	c.addRows(nameOf(data.SQL), data.CommandTag.RowsAffected())
}

// TraceBatchEnd satisfies pgx.BatchTracer.
func (c *QueryCounter) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

// Batches is how many batches were sent (each one round trip, however many statements it holds).
func (c *QueryCounter) Batches() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.batches
}

// Reset forgets every count.
func (c *QueryCounter) Reset() {
	c.mu.Lock()
	clear(c.names)
	clear(c.rows)
	c.batches = 0
	c.mu.Unlock()
}

// Counts is a copy of the counts by query name.
func (c *QueryCounter) Counts() map[string]int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return maps.Clone(c.names)
}

// Total is how many statements ran.
func (c *QueryCounter) Total() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, v := range c.names {
		n += v
	}
	return n
}

// Matching is the counts of the names that start with prefix.
func (c *QueryCounter) Matching(prefix string) map[string]int {
	out := map[string]int{}
	for name, n := range c.Counts() {
		if strings.HasPrefix(name, prefix) {
			out[name] = n
		}
	}
	return out
}

// BeforeStatement is a pgx tracer that runs fn once, just before the first statement named name (the
// sqlc "-- name: X") starts, on the connection's own thread. A test sets it as a pool's
// ConnConfig.Tracer to make a write land between two statements of one read, proving the read's
// snapshot, not its luck.
type BeforeStatement struct {
	name string
	once sync.Once
	fn   func()
}

// NewBeforeStatement returns the tracer.
func NewBeforeStatement(name string, fn func()) *BeforeStatement {
	return &BeforeStatement{name: name, fn: fn}
}

// TraceQueryStart runs fn the first time the named statement starts.
func (b *BeforeStatement) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if rest, ok := strings.CutPrefix(data.SQL, "-- name: "); ok {
		if name, _, _ := strings.Cut(rest, " "); name == b.name {
			b.once.Do(b.fn)
		}
	}
	return ctx
}

// TraceQueryEnd satisfies pgx.QueryTracer.
func (b *BeforeStatement) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}
