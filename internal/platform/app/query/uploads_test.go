package query_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/domain/contactupload"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
)

type fakeUploadReader struct{ rows []query.UploadRecord }

func (f fakeUploadReader) GetUpload(_ context.Context, id contactupload.ID) (query.UploadRecord, error) {
	for _, r := range f.rows {
		if r.Upload.ID == id {
			return r, nil
		}
	}
	return query.UploadRecord{}, contactupload.ErrNotFound
}

func (f fakeUploadReader) ListUploads(_ context.Context, _ listquery.Sort, _ pagination.Cursor, limit int) ([]query.UploadRecord, error) {
	return f.rows[:min(limit, len(f.rows))], nil
}

func upload(id string, approved bool, pending int, counts map[string]int) query.UploadRecord {
	s := contactupload.Snapshot{ID: contactupload.ID(id), FileName: id + ".xlsx", UploadedAt: time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC), Rows: 3, Created: 3}
	if approved {
		s.Approval = &contactupload.Approval{Tier: platformlead.TierStandard, Reason: "ok"}
	}
	return query.UploadRecord{Upload: s, StateCounts: counts, Pending: pending, Counted: true, ApprovedCount: counts["verified"]}
}

func TestContactUpload_StateDerived(t *testing.T) {
	t.Parallel()
	h := query.NewGetUploadHandler(fakeUploadReader{rows: []query.UploadRecord{
		upload("open", false, 3, map[string]int{"new": 3}),
		upload("approving", true, 2, map[string]int{"new": 2, "verified": 1}),
		upload("approved", true, 0, map[string]int{"verified": 2, "rejected": 1}),
		// an approved upload whose only open contact is marked do-not-contact has nothing left to verify
		upload("marked", true, 0, map[string]int{"new": 1, "verified": 2}),
	}})
	for id, want := range map[string]string{"open": "open", "approving": "approving", "approved": "approved", "marked": "approved"} {
		v, err := h.Handle(t.Context(), contactupload.ID(id))
		require.NoError(t, err)
		require.Equal(t, want, v.State, id)
	}
	v, _ := h.Handle(t.Context(), "approved")
	require.Equal(t, 2, v.Approval.ApprovedCount)
	require.Equal(t, &query.UploadStateCounts{Verified: 2, Rejected: 1}, v.StateCounts)
}

func TestUploadList_CarriesNoCounts(t *testing.T) {
	t.Parallel()
	r := upload("approving", true, 1, nil)
	r.Counted, r.StateCounts = false, map[string]int{}
	h := query.NewListUploadsHandler(fakeUploadReader{rows: []query.UploadRecord{r}})
	page, err := h.Handle(t.Context(), query.ListUploadsQuery{PageSize: 10})
	require.NoError(t, err)
	require.Equal(t, query.UploadApproving, page.Items[0].State)
	require.Nil(t, page.Items[0].StateCounts, "the list never counts an upload's contacts")

	_, err = query.NewGetUploadHandler(fakeUploadReader{}).Handle(t.Context(), "missing")
	require.ErrorIs(t, err, query.ErrUploadNotFound)
}

// The list's cursors are bound to the list: a cursor of another list is refused, and this list's own round trips through next_cursor.
func TestListUploads_CursorIsBoundToTheList(t *testing.T) {
	t.Parallel()
	idA, idB := "01a28a6d-4bdd-7383-ad7d-9c5e926c5120", "01a28a6d-4bdd-7383-ad7d-9c5e926c5121"
	rows := []query.UploadRecord{upload(idA, false, 0, nil), upload(idB, false, 0, nil)}
	sort := listquery.Sort{Key: query.SortUploadedAt, Dir: listquery.Desc}
	page, err := query.NewListUploadsHandler(fakeUploadReader{rows: rows}).Handle(t.Context(), query.ListUploadsQuery{Sort: sort, PageSize: 1})
	require.NoError(t, err)
	require.True(t, page.HasMore)
	c, err := pagination.DecodeBound(page.NextCursor, query.UploadsCursorBind, sort.String(), pagination.ValueTime)
	require.NoError(t, err)
	require.Equal(t, idA, c.ID)
	_, err = pagination.DecodeBound(page.NextCursor, "platform.unverified_contacts", sort.String(), pagination.ValueTime)
	require.Error(t, err, "another list's bind refuses this list's cursor")
	_, err = pagination.DecodeFor(page.NextCursor, sort.String(), pagination.ValueTime)
	require.Error(t, err, "an unbound decode refuses a bound cursor")
}
