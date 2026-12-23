//go:build integration

package hosttest

import (
	"encoding/json"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/messaging/messagingtest"
	stddb "github.com/leadkart/leadkart-go/internal/common/testsupport/stddb"
)

// writeAuditRow is one audit row as the edge write audit leaves it.
type WriteAuditRow struct {
	Action        string
	UserID        string
	TenantID      string
	Succeeded     bool
	FailureReason string
	ActOperatorID string
	ActReason     string
	ActSessionID  string
	CorrelationID string
	Payload       struct {
		Method       string            `json:"method"`
		Route        string            `json:"route"`
		PathIDs      map[string]string `json:"path_ids"`
		Status       int               `json:"status"`
		Code         string            `json:"code"`
		CommandID    string            `json:"command_id"`
		MembershipID string            `json:"membership_id"`
		IsSuperUser  bool              `json:"is_super_user"`
		IsPlatform   bool              `json:"is_platform"`
		Reason       string            `json:"reason"`
		Targets      map[string]string `json:"targets"`
		Stage        string            `json:"stage"`
		Format       string            `json:"format"`
		Rows         *int              `json:"rows"`
		Params       map[string]string `json:"params"`
	}
}

// writeAuditRows reads, oldest first, every audit row naming route whose path value name is value:
// one request's rows, whatever their action.
func WriteAuditRows(t *testing.T, pool *pgxpool.Pool, route, name, value string) []WriteAuditRow {
	t.Helper()
	rows, err := stddb.New(pool).ListAuditRowsOfRoute(t.Context(), stddb.ListAuditRowsOfRouteParams{Route: route, Name: name, Value: value})
	if err != nil {
		t.Fatalf("read audit rows: %v", err)
	}
	var out []WriteAuditRow
	for _, row := range rows {
		r := WriteAuditRow{Action: row.Action, UserID: row.UserID, TenantID: row.TenantID, Succeeded: row.Succeeded, FailureReason: row.FailureReason,
			ActOperatorID: row.ActOperatorID, ActReason: row.ActReason, CorrelationID: row.CorrelationID, ActSessionID: row.ActSessionID}
		if err := json.Unmarshal(row.Payload, &r.Payload); err != nil {
			t.Fatalf("audit payload %s: %v", row.Payload, err)
		}
		out = append(out, r)
	}
	return out
}

// impersonationEndEvents reads the end events of one session from the outbox, oldest first (read-only:
// every call sees them all).
func ImpersonationEndEvents(t *testing.T, pool *pgxpool.Pool, sessionID string) []map[string]any { // arch-test:bare-any-generic — a free-form event payload in a test
	t.Helper()
	var out []map[string]any // arch-test:bare-any-generic — a free-form event payload in a test
	for _, row := range messagingtest.DrainOutbox(t.Context(), t, pool) {
		if row.Message.Metadata.Get(messaging.HeaderEventType) != "identity.impersonation_ended.v1" {
			continue
		}
		var p map[string]any // arch-test:bare-any-generic — a free-form event payload in a test
		if err := json.Unmarshal(row.Message.Payload, &p); err != nil {
			t.Fatalf("event payload: %v", err)
		}
		if p["session_id"] == sessionID {
			out = append(out, p)
		}
	}
	return out
}
