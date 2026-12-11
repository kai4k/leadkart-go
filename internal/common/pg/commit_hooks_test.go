package pg

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
)

// savepointTx is a transaction whose savepoints open, release and roll back without a database.
type savepointTx struct{ pgx.Tx }

func (savepointTx) Begin(context.Context) (pgx.Tx, error) { return savepointTx{}, nil }
func (savepointTx) Commit(context.Context) error           { return nil }
func (savepointTx) Rollback(context.Context) error         { return nil }

// T11 review m2: a hook a step registers under a savepoint runs only if that step's writes do: it joins
// the transaction's hooks when the savepoint is released, and is dropped with a step rolled back to it.
func TestWithinSavepoint_KeepsOnlyTheHooksOfAReleasedStep(t *testing.T) {
	t.Parallel()
	hooks := &commitHooks{}
	ctx := withCommitHooks(contextWithTx(t.Context(), savepointTx{}), hooks)
	var ran []string
	hook := func(name string) func(context.Context) { return func(context.Context) { ran = append(ran, name) } }
	boom := errors.New("the step failed")

	tr := &Transactor{}
	if err := tr.WithinSavepoint(ctx, func(ctx context.Context) error {
		OnCommit(ctx, hook("rolled back"))
		return boom
	}); !errors.Is(err, boom) {
		t.Fatalf("failed step = %v, want its error", err)
	}
	if err := tr.WithinSavepoint(ctx, func(ctx context.Context) error {
		OnCommit(ctx, hook("released"))
		return tr.WithinSavepoint(ctx, func(ctx context.Context) error {
			OnCommit(ctx, hook("nested"))
			return nil
		})
	}); err != nil {
		t.Fatalf("released step = %v", err)
	}
	if len(ran) != 0 {
		t.Fatalf("hooks ran before the commit: %v", ran)
	}
	hooks.run(ctx)
	if len(ran) != 2 || ran[0] != "released" || ran[1] != "nested" {
		t.Fatalf("hooks run at commit = %v, want [released nested]", ran)
	}
}
