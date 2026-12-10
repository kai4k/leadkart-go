package ports

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
)

// ADR 0079 amendment fix round 1: a change the database rolled back in a deadlock (two email
// moves crossing) is 409 write_conflict, which the client retries; the ADR's "409, retry".
func TestWriteAuthorityError_AWriteConflictIs409Retryable(t *testing.T) {
	t.Parallel()
	err := fmt.Errorf("admin_email_change: %w", fmt.Errorf("%w: %w", command.ErrWriteConflict, &pgconn.PgError{Code: pg.SQLStateDeadlockDetected}))
	rec := httptest.NewRecorder()
	if !writeAuthorityError(rec, err) {
		t.Fatal("a write conflict was not answered")
	}
	var body struct {
		Error string `json:"error"`
	}
	if rec.Code != http.StatusConflict || json.Unmarshal(rec.Body.Bytes(), &body) != nil || body.Error != ErrCodeWriteConflict {
		t.Fatalf("answered %d %s, want 409 write_conflict", rec.Code, rec.Body)
	}
}
