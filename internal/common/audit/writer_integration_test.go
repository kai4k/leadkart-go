//go:build integration

package audit_test

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/goleak"

	"github.com/leadkart/leadkart-go/internal/common/audit"
	"github.com/leadkart/leadkart-go/internal/common/audit/audittest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
)

// nolint:gochecknoglobals // canonical TestMain shared-fixture pattern
var sharedPG *pgtest.Container

func TestMain(m *testing.M) {
	code := pgtest.RunMain(m, pgtest.Config{}, func(c *pgtest.Container) {
		sharedPG = c
	})
	if err := goleak.Find(pgtest.GoleakOptions()...); err != nil {
		fmt.Fprintf(os.Stderr, "goleak: %v\n", err)
		if code == 0 {
			code = 1
		}
	}
	os.Exit(code)
}

// statementCount counts the statements a pool sends.
type statementCount struct{ n atomic.Int64 }

func (s *statementCount) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	s.n.Add(1)
	return ctx
}

func (*statementCount) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// tracedPool is a pool of the application role whose statements are counted.
func tracedPool(t *testing.T) (*pgxpool.Pool, *statementCount) {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(sharedPG.AppDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	count := &statementCount{}
	cfg.ConnConfig.Tracer = count
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := pool.Ping(t.Context()); err != nil {
		t.Fatal(err)
	}
	count.n.Store(0)
	return pool, count
}

// Review AUD N2-3: WriteStrictMany writes every row in ONE statement, NULLs for absent ids; a row that
// cannot be written fails the statement, and none of the batch is written.
func TestWriteStrictMany_WritesEveryRowInOneStatementOrNone(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	pool, statements := tracedPool(t)
	w := audit.NewWriter(pool, slog.New(slog.DiscardHandler), time.Now)
	action := "test.batch." + uuid.NewString()
	user := uuid.New()
	entries := []audit.Entry{
		{Action: action, UserID: user, TenantID: uuid.New(), Succeeded: true, Payload: audit.NewPayload(audit.Write{Suppressed: 3})},
		{Action: action, UserID: uuid.Nil, TenantID: uuid.Nil, Succeeded: true, FailureReason: "", ActReason: "tenant-via-path"},
		{Action: action, UserID: uuid.New(), Succeeded: true, Duration: 7 * time.Millisecond},
	}
	if err := w.WriteStrictMany(ctx, entries); err != nil {
		t.Fatalf("WriteStrictMany: %v", err)
	}
	if got := statements.n.Load(); got != 1 {
		t.Fatalf("%d statements for %d rows, want one", got, len(entries))
	}
	if got := audittest.CountByAction(t, sharedPG.Pool(t), action); got != int64(len(entries)) {
		t.Fatalf("%d rows written, want %d", got, len(entries))
	}

	broken := "test.batch." + uuid.NewString()
	if err := w.WriteStrictMany(ctx, []audit.Entry{
		{Action: broken, UserID: uuid.New(), Succeeded: true},
		{Action: broken, UserID: uuid.New(), Succeeded: true, ActReason: "a\x00b"},
	}); err == nil {
		t.Fatal("a batch with an unwritable row answered success")
	}
	if got := audittest.CountByAction(t, sharedPG.Pool(t), broken); got != 0 {
		t.Fatalf("%d rows of a failed batch written, want none", got)
	}
	statements.n.Store(0)
	if err := w.WriteStrictMany(ctx, nil); err != nil || statements.n.Load() != 0 {
		t.Fatalf("no rows: %v, %d statements; want nothing sent", err, statements.n.Load())
	}
}

// Review AUD N3-1: a batch whose rows carry their ids can be sent again after an error that hid its
// commit (the client's deadline after COMMIT): the re-send writes nothing twice, and a new row in it is
// still written.
func TestWriteStrictMany_ASecondSendOfNamedRowsWritesNothingTwice(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	w := audit.NewWriter(sharedPG.Pool(t), slog.New(slog.DiscardHandler), time.Now)
	action := "test.batch.resend." + uuid.NewString()
	first := []audit.Entry{
		{ID: uuid.New(), Action: action, UserID: uuid.New(), Succeeded: true, Payload: audit.NewPayload(audit.Write{Suppressed: 3})},
		{ID: uuid.New(), Action: action, UserID: uuid.New(), Succeeded: true, Payload: audit.NewPayload(audit.Write{Suppressed: 4})},
	}
	if err := w.WriteStrictMany(ctx, first); err != nil { // committed; the caller saw an error and re-sends
		t.Fatalf("first send: %v", err)
	}
	if err := w.WriteStrictMany(ctx, first); err != nil {
		t.Fatalf("re-send: %v", err)
	}
	if got := audittest.CountByAction(t, sharedPG.Pool(t), action); got != int64(len(first)) {
		t.Fatalf("%d rows after the re-send, want %d", got, len(first))
	}
	more := append(slices.Clone(first), audit.Entry{ID: uuid.New(), Action: action, UserID: uuid.New(), Succeeded: true})
	if err := w.WriteStrictMany(ctx, more); err != nil {
		t.Fatalf("a re-send with a new row: %v", err)
	}
	if got := audittest.CountByAction(t, sharedPG.Pool(t), action); got != int64(len(first)+1) {
		t.Fatalf("%d rows, want the two once and the new one", got)
	}
}

// The writer stores an entry's Payload and nothing else: the bytes a reader hands back (Stored) are never
// written, so a free-form document, whole or in part, cannot reach the trail through an Entry.
func TestWriter_StoresOnlyADeclaredPayload(t *testing.T) {
	t.Parallel()
	w := audit.NewWriter(sharedPG.Pool(t), slog.New(slog.DiscardHandler), time.Now)
	action := "test.stored." + uuid.NewString()
	planted := audit.Entry{Action: action, Succeeded: true, Stored: []byte(`{"body":{"password":"planted"}}`)}
	if err := w.WriteStrict(t.Context(), planted); err != nil {
		t.Fatalf("WriteStrict: %v", err)
	}
	if err := w.WriteStrictMany(t.Context(), []audit.Entry{planted}); err != nil {
		t.Fatalf("WriteStrictMany: %v", err)
	}
	if got := audittest.CountByAction(t, sharedPG.Pool(t), action); got != 2 {
		t.Fatalf("%d rows written, want 2", got)
	}
	if row, _ := audittest.RowByAction(t, sharedPG.Pool(t), action); row.Payload != nil {
		t.Fatalf("payload = %s, want none", row.Payload)
	}
}
