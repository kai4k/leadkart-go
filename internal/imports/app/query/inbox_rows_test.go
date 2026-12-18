package query_test

import (
	"bytes"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/imports/app/query"
	"github.com/leadkart/leadkart-go/internal/imports/domain/importlog"
	"github.com/leadkart/leadkart-go/internal/imports/domain/inbox"
	"github.com/leadkart/leadkart-go/internal/imports/domain/inbox/inboxtest"
)

var (
	inboxAt     = time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	inboxTenant = tenant.ID("0190a000-0000-7000-8000-00000000000a")
	inboxImport = "0190b000-0000-7000-8000-000000000001"
	p9          = inbox.ID("0190d000-0000-7000-8000-000000000009")
	b1          = inbox.ID("0190d000-0000-7000-8000-0000000000b1")
	s1          = inbox.ID("0190d000-0000-7000-8000-0000000000c1")
)

func holdRow(t *testing.T, rows *inboxtest.FakeRepository, tid tenant.ID, id inbox.ID, kind, key string, waitingFor *inbox.Ref, at time.Time) {
	t.Helper()
	reasons := []inbox.Reason{{Code: "invalid", Field: "mrp"}}
	if waitingFor != nil {
		reasons = []inbox.Reason{{Code: "waiting_for", Field: "product_key", Ref: waitingFor}}
	}
	r, err := inbox.NewRow(inbox.NewRowInput{ID: id, TenantID: tid, ImportID: inboxImport, Kind: kind, SourceKey: key,
		Payload: []byte(`{"source_key":"` + key + `"}`), Fingerprint: bytes.Repeat([]byte{byte(len(id) + len(key))}, inbox.FingerprintBytes),
		Reasons: reasons, WaitingFor: waitingFor, Actor: importlog.Actor{MembershipID: membership.ID(uuid.NewString())}, Now: at})
	require.NoError(t, err)
	_, err = rows.AddMany(t.Context(), r)
	require.NoError(t, err)
}

// seededInbox holds product P9 to fix, batch B1 waiting for it, supplier S1 to fix and another
// company's product row.
func seededInbox(t *testing.T) *inboxtest.FakeRepository {
	t.Helper()
	rows := inboxtest.NewFakeRepository()
	holdRow(t, rows, inboxTenant, p9, "products", "P9", nil, inboxAt)
	holdRow(t, rows, inboxTenant, b1, "batches", "B1", &inbox.Ref{Kind: "products", SourceKey: "P9"}, inboxAt.Add(time.Minute))
	holdRow(t, rows, inboxTenant, s1, "suppliers", "S1", nil, inboxAt.Add(2*time.Minute))
	holdRow(t, rows, tenant.ID(uuid.NewString()), inbox.ID(uuid.NewString()), "products", "P9", nil, inboxAt)
	return rows
}

func mayAll(bulkimport.Kind) bool { return true }

func TestGetInboxRow_AnswersTheRowAndItsWaitingChildren(t *testing.T) {
	t.Parallel()
	h := query.NewGetInboxRowHandler(seededInbox(t))
	v, err := h.Handle(t.Context(), query.GetInboxRowQuery{TenantID: inboxTenant, ID: p9, May: mayAll})
	require.NoError(t, err)
	require.Equal(t, p9.String(), v.ID)
	require.Equal(t, inboxImport, v.ImportID)
	require.Equal(t, "products", v.Kind)
	require.Equal(t, "P9", v.SourceKey)
	require.Equal(t, inbox.StatusOpen, v.Status)
	require.JSONEq(t, `{"source_key":"P9"}`, string(v.Payload))
	require.Equal(t, []bulkimport.Reason{{Code: "invalid", Field: "mrp"}}, v.Reasons)
	require.Nil(t, v.WaitingFor)
	require.Equal(t, []query.ChildView{{ID: b1.String(), Kind: "batches", SourceKey: "B1", Status: inbox.StatusOpen}}, v.WaitingChildren)
	require.Equal(t, inboxAt, v.CreatedAt)
	require.Zero(t, v.Version)

	child, err := h.Handle(t.Context(), query.GetInboxRowQuery{TenantID: inboxTenant, ID: b1, May: mayAll})
	require.NoError(t, err)
	require.Equal(t, &bulkimport.Ref{Kind: bulkimport.KindProducts, SourceKey: "P9"}, child.WaitingFor)
	require.Empty(t, child.WaitingChildren)
}

// Another company's row, a row of a kind the caller may not import and an unknown id read the same.
func TestGetInboxRow_NotTheCallersIsNotFound(t *testing.T) {
	t.Parallel()
	h := query.NewGetInboxRowHandler(seededInbox(t))
	onlySuppliers := func(k bulkimport.Kind) bool { return k == bulkimport.KindSuppliers }
	_, err := h.Handle(t.Context(), query.GetInboxRowQuery{TenantID: inboxTenant, ID: p9, May: onlySuppliers})
	require.ErrorIs(t, err, query.ErrInboxRowNotFound)
	_, err = h.Handle(t.Context(), query.GetInboxRowQuery{TenantID: tenant.ID(uuid.NewString()), ID: p9, May: mayAll})
	require.ErrorIs(t, err, query.ErrInboxRowNotFound)
}

func TestListInbox_PagesTheKindsAsked(t *testing.T) {
	t.Parallel()
	h := query.NewListInboxHandler(seededInbox(t))
	page, err := h.Handle(t.Context(), query.ListInboxQuery{TenantID: inboxTenant,
		Kinds: []bulkimport.Kind{bulkimport.KindProducts, bulkimport.KindBatches}, Status: inbox.StatusOpen, PageSize: 1})
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	require.Equal(t, b1.String(), page.Items[0].ID, "newest first")
	require.True(t, page.HasMore)
	cursor, err := pagination.Decode(page.NextCursor, pagination.BindTenant(pagination.ListImportsInbox, inboxTenant))
	require.NoError(t, err)
	next, err := h.Handle(t.Context(), query.ListInboxQuery{TenantID: inboxTenant,
		Kinds: []bulkimport.Kind{bulkimport.KindProducts, bulkimport.KindBatches}, Status: inbox.StatusOpen, Cursor: cursor, PageSize: 1})
	require.NoError(t, err)
	require.Equal(t, p9.String(), next.Items[0].ID)
	require.False(t, next.HasMore)

	none, err := h.Handle(t.Context(), query.ListInboxQuery{TenantID: inboxTenant, Status: inbox.StatusOpen})
	require.NoError(t, err)
	require.Empty(t, none.Items, "no kind asked (the caller may import none) lists nothing, never every kind")

	resolved, err := h.Handle(t.Context(), query.ListInboxQuery{TenantID: inboxTenant, Kinds: []bulkimport.Kind{bulkimport.KindSuppliers},
		Status: inbox.StatusResolved})
	require.NoError(t, err)
	require.Empty(t, resolved.Items)
}

// M5: a row's read names only the children of kinds the caller may import; fetching another kind's
// child is 404, so its key is not answered here either.
func TestGetInboxRow_NamesOnlyTheChildrenTheCallerMayImport(t *testing.T) {
	t.Parallel()
	rows := seededInbox(t)
	bill := inbox.ID("0190d000-0000-7000-8000-0000000000d1")
	holdRow(t, rows, inboxTenant, bill, "opening_bills", "X1", &inbox.Ref{Kind: "products", SourceKey: "P9"}, inboxAt.Add(3*time.Minute))
	onlyCatalog := func(k bulkimport.Kind) bool { return k == bulkimport.KindProducts || k == bulkimport.KindBatches }
	v, err := query.NewGetInboxRowHandler(rows).Handle(t.Context(), query.GetInboxRowQuery{TenantID: inboxTenant, ID: p9, May: onlyCatalog})
	require.NoError(t, err)
	require.Equal(t, []query.ChildView{{ID: b1.String(), Kind: "batches", SourceKey: "B1", Status: inbox.StatusOpen}}, v.WaitingChildren)
}

// Final review M5: a row's read names at most query.MaxWaitingChildren children, oldest first, and
// counts every child of the kinds the caller may import in WaitingChildrenTotal.
func TestGetInboxRow_CapsTheWaitingChildrenAndCountsThemAll(t *testing.T) {
	t.Parallel()
	rows := seededInbox(t) // B1 waits for P9
	for i := range query.MaxWaitingChildren + 5 {
		holdRow(t, rows, inboxTenant, inbox.ID(uuid.NewString()), "batches", fmt.Sprintf("B%d", i+2),
			&inbox.Ref{Kind: "products", SourceKey: "P9"}, inboxAt.Add(time.Duration(i+2)*time.Minute))
	}
	holdRow(t, rows, inboxTenant, inbox.ID(uuid.NewString()), "opening_bills", "X1", &inbox.Ref{Kind: "products", SourceKey: "P9"}, inboxAt)
	onlyCatalog := func(k bulkimport.Kind) bool { return k == bulkimport.KindProducts || k == bulkimport.KindBatches }
	v, err := query.NewGetInboxRowHandler(rows).Handle(t.Context(), query.GetInboxRowQuery{TenantID: inboxTenant, ID: p9, May: onlyCatalog})
	require.NoError(t, err)
	require.Len(t, v.WaitingChildren, query.MaxWaitingChildren)
	require.Equal(t, b1.String(), v.WaitingChildren[0].ID, "oldest first")
	require.Equal(t, query.MaxWaitingChildren+6, v.WaitingChildrenTotal, "every batch waiting, never the bill the caller may not import")

	few, err := query.NewGetInboxRowHandler(seededInbox(t)).Handle(t.Context(), query.GetInboxRowQuery{TenantID: inboxTenant, ID: p9, May: mayAll})
	require.NoError(t, err)
	require.Equal(t, 1, few.WaitingChildrenTotal)
}
