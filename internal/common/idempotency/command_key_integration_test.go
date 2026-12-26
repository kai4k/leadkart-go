//go:build integration

package idempotency_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/idempotency"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	testdb "github.com/leadkart/leadkart-go/internal/common/testsupport/db"
)

// TestCommandKey_BooksOnceAcrossInstances runs two instances (own pool, own middleware) over one
// database: the command key commits with the business row, or neither does.
func TestCommandKey_BooksOnceAcrossInstances(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	open := func(dsn string) *pgxpool.Pool {
		pool, err := pgxpool.New(ctx, dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pool.Close)
		return pool
	}
	owner := open(sharedPG.OwnerDSN(t))
	admin := testdb.New(owner)
	for _, ddl := range []func(context.Context) error{admin.CreateFailTargetsTable, admin.GrantFailTargets} {
		if err := ddl(ctx); err != nil {
			t.Fatal(err)
		}
	}

	// meet holds both requests inside their transactions until each has written, so both are past
	// every check made before the commit.
	instance := func(meet func(), fail bool) http.Handler {
		pool := open(sharedPG.AppDSN(t))
		tx := pg.NewTransactor(pool)
		return requiredChain(idempotency.NewPostgresStore(pool), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			err := tx.WithinTxPgx(r.Context(), pg.TxScopePlatform, func(ctx context.Context, q pgx.Tx) error {
				if err := testdb.New(q).InsertFailTarget(ctx, new(r.Header.Get(idempotency.CommandIDHeader))); err != nil {
					return err
				}
				meet()
				if fail {
					return errors.New("refused")
				}
				return nil
			})
			if err != nil {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusCreated)
		}))
	}
	post := func(h http.Handler, id string) int {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, moneyPOST(t, id))
		return w.Code
	}
	booked := func(id string) int64 {
		n, err := admin.CountFailTargets(ctx, &id)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}

	var both sync.WaitGroup
	both.Add(2)
	meet := func() { both.Done(); both.Wait() }
	a, b := instance(meet, false), instance(meet, false)
	id := uuid.NewString()
	codes := make([]int, 2)
	var done sync.WaitGroup
	for i, h := range []http.Handler{a, b} {
		done.Go(func() { codes[i] = post(h, id) })
	}
	done.Wait()
	if codes[0]+codes[1] != http.StatusCreated+http.StatusConflict || booked(id) != 1 {
		t.Fatalf("the same moment: answers %v, booked %d times", codes, booked(id))
	}

	// Long after: the replay cache has forgotten the answer, the command key has not.
	if err := admin.ForgetCommandReplays(ctx); err != nil {
		t.Fatal(err)
	}
	if code := post(instance(func() {}, false), id); code != http.StatusConflict || booked(id) != 1 {
		t.Fatalf("after the replay cache: %d, booked %d times", code, booked(id))
	}

	// A failed request releases nothing and takes nothing: its retry books.
	id = uuid.NewString()
	if code := post(instance(func() {}, true), id); code != http.StatusInternalServerError || booked(id) != 0 {
		t.Fatalf("a failed request: %d, booked %d times", code, booked(id))
	}
	if code := post(instance(func() {}, false), id); code != http.StatusCreated || booked(id) != 1 {
		t.Fatalf("its retry: %d, booked %d times", code, booked(id))
	}
}

// TestCommandKey_RefusesASecondWritingTransaction keeps a command of many transactions off the list: its
// second write does not commit and the answer is a 500, even from a handler that swallows the refusal.
func TestCommandKey_RefusesASecondWritingTransaction(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	owner, err := pgxpool.New(ctx, sharedPG.OwnerDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(owner.Close)
	pool, err := pgxpool.New(ctx, sharedPG.AppDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	admin := testdb.New(owner)
	for _, ddl := range []func(context.Context) error{admin.CreateFailTargetsTable, admin.GrantFailTargets} {
		if err := ddl(ctx); err != nil {
			t.Fatal(err)
		}
	}
	tx := pg.NewTransactor(pool)
	id := uuid.NewString()
	var second error
	chain := requiredChain(idempotency.NewPostgresStore(pool), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		write := func() error {
			return tx.WithinTxPgx(r.Context(), pg.TxScopePlatform, func(ctx context.Context, q pgx.Tx) error {
				return testdb.New(q).InsertFailTarget(ctx, &id)
			})
		}
		if err := write(); err != nil {
			t.Error(err)
		}
		second = write()
		w.WriteHeader(http.StatusCreated)
	}))
	w := httptest.NewRecorder()
	chain.ServeHTTP(w, moneyPOST(t, id))
	n, err := admin.CountFailTargets(ctx, &id)
	if err != nil {
		t.Fatal(err)
	}
	if !errors.Is(second, pg.ErrCommandSecondWrite) || n != 1 || w.Code != http.StatusInternalServerError ||
		!strings.Contains(w.Body.String(), "idempotency.second_write") {
		t.Fatalf("second write: %v, booked %d times, answer %d %s", second, n, w.Code, w.Body)
	}
}
