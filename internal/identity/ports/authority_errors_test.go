package ports

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/leadkart/leadkart-go/internal/common/impersonationrefusal"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/savedview"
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

// The wire contract of every refusal a user or role write can answer: the status and code per
// domain error (the rules themselves are proven in domain/authority and app/command).
func TestAuthorityRefusals_StatusAndCode(t *testing.T) {
	t.Parallel()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPatch, "/", nil)
	type answer func(http.ResponseWriter, error)
	roles := func(w http.ResponseWriter, err error) { writeRoleMutationError(w, log, r, err) }
	users := func(w http.ResponseWriter, err error) { writeUserMutationError(w, log, r, err) }
	saved := func(w http.ResponseWriter, err error) { writeSavedViewError(w, r, log, err) }
	for _, c := range []struct {
		write  answer
		err    error
		status int
		code   string
	}{
		{users, authority.ErrSelfTarget, 403, "self_modification_forbidden"},
		{users, authority.ErrInsufficientRank, 403, "insufficient_rank"},
		{users, authority.ErrGrantExceedsAuthority, 403, "grant_exceeds_authority"},
		{users, authority.ErrAdminTierOnly, 403, "admin_tier_required"},
		{users, authority.ErrOwnershipAuthorityRequired, 403, "ownership_authority_required"},
		{users, impersonationrefusal.Err, 403, "impersonation_not_allowed"},
		{users, authority.ErrNoAuthority, 403, "forbidden"},
		{users, authority.ErrNotApprover, 403, "forbidden"},
		{users, authority.ErrLastOwnerProtected, 409, "last_owner_protected"},
		{users, authority.ErrOwnerProtected, 409, "owner_protected"},
		{users, authority.ErrManagerNotEligible, 422, "manager_not_eligible"},
		{users, command.ErrHandoverAssigneeNotEligible, 422, "assignee_not_eligible"},
		{users, command.ErrHandoverAssigneeLacksPermission, 422, "assignee_not_eligible"},
		{roles, authority.ErrRoleLevelBreaksReporting, 422, "role_level_breaks_reporting"},
		{roles, authority.ErrRoleParentNotEligible, 422, "role_parent_not_eligible"},
		{roles, role.ErrSystemDefault, 409, "role_system_default"},
		{roles, role.ErrInactive, 409, "role_inactive"},
		{roles, &command.RoleInUseError{Holders: 2, ActiveHolders: 1}, 409, "role_in_use"},
		{roles, command.ErrPermissionUnknown, 422, "permission_unknown"},
		{roles, role.ErrNotFound, 404, "role_not_found"},
		{roles, role.ErrNameTaken, 409, "role_name_taken"},
		{roles, role.ErrInvalid, 422, "role_invalid"},
		{users, command.ErrRoleNotFound, 404, "role_not_found"},
		{users, membership.ErrNotFound, 404, "user_not_found"},
		{users, membership.ErrLeft, 409, "user_left"},
		{users, membership.ErrInvalid, 422, "user_invalid"},
		{saved, savedview.ErrNotFound, 404, "view_not_found"},
		{saved, savedview.ErrNameTaken, 409, "view_name_taken"},
		{saved, savedview.ErrUnknownList, 422, "unknown_list"},
		{saved, savedview.ErrNotAlertable, 422, "view_not_alertable"},
		{saved, savedview.ErrInvalidPayload, 422, "invalid_payload"},
	} {
		rec := httptest.NewRecorder()
		c.write(rec, fmt.Errorf("command: %w", c.err))
		var body struct {
			Error string `json:"error"`
		}
		if rec.Code != c.status || json.Unmarshal(rec.Body.Bytes(), &body) != nil || body.Error != c.code {
			t.Errorf("%v: answered %d %s, want %d %s", c.err, rec.Code, rec.Body, c.status, c.code)
		}
	}
}
