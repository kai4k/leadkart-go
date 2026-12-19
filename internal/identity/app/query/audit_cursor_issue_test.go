package query_test

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/audit"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pagination/bindtest"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// LF-SB-2 (I1): a feed whose cursor the query handler mints over an injected reader issues a next_cursor that opens under its own list and scope.

func twoAuditEntries() []audit.Entry {
	at := time.Date(2026, 11, 26, 9, 30, 0, 0, time.UTC)
	return []audit.Entry{
		{ID: uuid.New(), Action: audit.ActionPlatformScopeRead, OccurredAtUTC: at},
		{ID: uuid.New(), Action: audit.ActionPlatformScopeRead, OccurredAtUTC: at.Add(-time.Minute)},
	}
}

func TestListAuditEventsByTenant_TheCursorItIssuesOpensUnderItsOwnList(t *testing.T) {
	t.Parallel()
	tid := tenant.ID(auditTenantUUID)
	page, err := query.NewListAuditEventsByTenantHandler(&fakeAuditReader{tenantEntries: twoAuditEntries()}).Handle(t.Context(), query.ListAuditEventsByTenantQuery{TenantID: tid, PageSize: 1})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	bindtest.OpensFor(t, page.NextCursor, pagination.BindTenant(pagination.ListIdentityAuditEvents, tid), query.AuditFeedSort, pagination.ValueTime)
}

func TestListPlatformAccess_TheCursorItIssuesOpensUnderItsOwnList(t *testing.T) {
	t.Parallel()
	page, err := query.NewListPlatformAccessHandler(&fakeAuditReader{accessEntries: twoAuditEntries()}).Handle(t.Context(), query.ListPlatformAccessQuery{PageSize: 1})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	bindtest.Opens(t, page.NextCursor, pagination.BindPlatform(pagination.ListIdentityPlatformAccess))
}
