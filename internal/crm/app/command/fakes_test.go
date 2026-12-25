package command_test

import (
	"context"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/domain/assignmenthistory"
	"github.com/leadkart/leadkart-go/internal/crm/domain/assignmenthistory/assignmenthistorytest"
	"github.com/leadkart/leadkart-go/internal/crm/domain/calllog"
	"github.com/leadkart/leadkart-go/internal/crm/domain/calllog/calllogtest"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead/crmleadtest"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder/remindertest"
)

// The per-aggregate fakes live in the canonical <aggregate>test/
// directories per TDL Wild Workouts canon — co-located with the
// aggregate they fake. The newFakeX helpers below are one-line
// aliases so existing tests don't need rewriting at the call sites.

func newFakeLeads() *crmleadtest.FakeRepository    { return crmleadtest.NewFakeRepository() }
func newFakeCallLogs() *calllogtest.FakeRepository { return calllogtest.NewFakeRepository() }
func newFakeHistory() *assignmenthistorytest.FakeRepository {
	return assignmenthistorytest.NewFakeRepository()
}
func newFakeReminders() *remindertest.FakeRepository { return remindertest.NewFakeRepository() }

// testTenantID is the tenant used by seedLead + every test command
// that needs a tenant scope. Pinning a single value keeps the
// per-aggregate fake's tenant-filter behavior aligned with the
// command's TenantID payload.
const testTenantID = tenancy.ID("01923400-0000-7000-8000-000000000001")

// fakeUoW satisfies pg.UnitOfWork without opening a real tx. Just
// runs the closure inline.
type fakeUoW struct{}

func (fakeUoW) WithinTx(ctx context.Context, _ pg.TxScope, fn func(ctx context.Context) error) error {
	return fn(ctx)
}

// newTestLeadID is the test-side CrmLead ID factory injected into
// command handlers per the `TestArch_HandlersInjectIDFactory`
// discipline. Production passes the equivalent shape from main.go.
func newTestLeadID() crmlead.ID { return crmlead.ID(ids.NewV7().String()) }

// newTestCallID is the test-side CallLog ID factory.
func newTestCallID() calllog.ID { return calllog.ID(ids.NewV7().String()) }

// newTestHistoryID is the test-side AssignmentHistory ID factory.
func newTestHistoryID() assignmenthistory.ID { return assignmenthistory.ID(ids.NewV7().String()) }

// newTestReminderID is the test-side Reminder ID factory injected into
// command handlers per the `TestArch_HandlersInjectIDFactory` discipline.
func newTestReminderID() reminder.ID { return reminder.ID(ids.NewV7().String()) }

// fixedSeed is the deterministic clock used by every seedLead caller
// across the command-test suite. Stable wall-clock keeps the emitted-
// event timestamps comparable between runs.
var fixedSeed = time.Date(2026, 6, 2, 9, 0, 0, 0, time.UTC)

// seedLead creates a fresh CrmLead inside the fake repository + returns
// its ID â€” used by every transition test. The lead carries
// [testTenantID] so per-aggregate fake tenant filtering aligns with
// the command's TenantID payload.
func seedLead(t *testing.T, r *crmleadtest.FakeRepository) crmlead.ID {
	t.Helper()
	l, err := crmlead.New(
		crmlead.ID(ids.NewV7().String()),
		testTenantID,
		crmlead.Profile{ContactName: "X", PhoneE164: "+919812345678"},
		"01923400-0000-7000-8000-cccccccc0001",
		fixedSeed,
	)
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := r.Add(t.Context(), l); err != nil {
		t.Fatalf("seed Add: %v", err)
	}
	return l.ID()
}
