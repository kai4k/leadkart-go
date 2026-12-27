package ports

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/impersonationrefusal"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/approval"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receivable"
)

func TestBulkApproveSkipCode(t *testing.T) {
	t.Parallel()
	for err, want := range map[error]string{
		approval.ErrInvalidTransition:   "not_pending",
		approval.ErrNotFound:            "approval_not_found",
		approval.ErrNotAbove:            "approval_not_found",
		approval.ErrSelfDecision:        "not_decider",
		approval.ErrNotSenior:           "not_decider",
		approval.ErrNotPermitted:        "not_decider",
		approval.ErrOverDeciderLimit:    "not_decider",
		impersonationrefusal.Err:        "not_decider",
		command.ErrWriteOffOutlived:     "write_off_outlived",
		command.ErrInvoiceNotFound:      "no_invoice",
		receivable.ErrOpening:           errCodeReceivableOpening,
		errors.New("the database fell"): "internal_error",
	} {
		require.Equal(t, want, bulkApproveSkipCode(fmt.Errorf("orders decide_approval: %w", err)), err.Error())
	}
}

func TestParseBulkApprove(t *testing.T) {
	t.Parallel()
	id := uuid.NewString()
	ids := make([]string, 0, command.MaxBulkApprovals+1)
	for range command.MaxBulkApprovals + 1 {
		ids = append(ids, `"`+uuid.NewString()+`"`)
	}
	for _, tc := range []struct {
		name, body, code string
		want             int
	}{
		{name: "one repeated", body: `{"approval_ids":["` + id + `","` + strings.ToUpper(id) + `"]}`, want: 1},
		{name: "none", body: `{"approval_ids":[]}`, code: "invalid_selection"},
		{name: "not an id", body: `{"approval_ids":["x"]}`, code: "invalid_approval_id"},
		{name: "an unknown field", body: `{"ids":["` + id + `"]}`, code: "invalid_body"},
		{name: "too many", body: `{"approval_ids":[` + strings.Join(ids, ",") + `]}`, code: "too_many_approvals"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := httptest.NewRecorder()
			got, _, ok := parseBulkApprove(w, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(tc.body)))
			require.Equal(t, tc.code == "", ok, w.Body.String())
			require.Len(t, got, tc.want)
			if tc.code != "" {
				require.Equal(t, http.StatusBadRequest, w.Code)
				require.Contains(t, w.Body.String(), tc.code)
			}
		})
	}
}
