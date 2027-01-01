//go:build integration

package seedtest_test

import (
	"context"
	"errors"
	"runtime"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/identity/adapters/db"
	"github.com/leadkart/leadkart-go/internal/identity/adapters/seedtest"
)

type failingRead struct {
	db.DBTX
	err error
}

func (f failingRead) QueryRow(context.Context, string, ...any) pgx.Row { return f }
func (f failingRead) Scan(...any) error                                { return f.err }

type fatalRecorder struct {
	testing.TB
	failed bool
}

func (r *fatalRecorder) Helper()      {}
func (r *fatalRecorder) Fatal(...any) { r.failed = true; runtime.Goexit() }

// A read that fails is a failed test, never "the browser has no counter row".
func TestDeviceFailureRow_OnlyNoRowsMeansNoRow(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		err   error
		fatal bool
	}{
		"no row":      {pgx.ErrNoRows, false},
		"read failed": {errors.New("connection reset"), true},
	} {
		rec := &fatalRecorder{TB: t}
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		done := make(chan struct{})
		go func() {
			defer close(done)
			seedtest.DeviceFailureRow(ctx, rec, failingRead{err: c.err}, uuid.NewString(), nil)
		}()
		<-done
		if rec.failed != c.fatal {
			t.Errorf("%s: fatal = %v, want %v", name, rec.failed, c.fatal)
		}
	}
}
