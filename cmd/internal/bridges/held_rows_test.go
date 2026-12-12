package bridges_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/cmd/internal/bridges"
	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	identityquery "github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	importsquery "github.com/leadkart/leadkart-go/internal/imports/app/query"
	"github.com/leadkart/leadkart-go/internal/imports/domain/inbox"
)

type emptyInbox struct{ err error }

func (e emptyInbox) GetByID(context.Context, tenant.ID, inbox.ID) (*inbox.Row, error) {
	if e.err != nil {
		return nil, e.err
	}
	return nil, inbox.ErrNotFound
}
func (emptyInbox) ListWaitingOn(context.Context, tenant.ID, inbox.Ref, []string, int) ([]*inbox.Row, error) {
	return nil, nil
}
func (emptyInbox) CountWaitingOn(context.Context, tenant.ID, inbox.Ref, []string) (int, error) {
	return 0, nil
}
func (emptyInbox) ListByFilter(context.Context, tenant.ID, inbox.Filter, pagination.Cursor, int) ([]*inbox.Row, error) {
	return nil, nil
}

// A row the inbox does not hold is the kernel's not-found and nothing else is: an unreadable inbox must
// stay another error, so a release is redelivered and never skipped as stale.
func TestHeldRows_NotFoundOnlyForARowTheInboxDoesNotHold(t *testing.T) {
	t.Parallel()
	_, err := bridges.HeldRows{Query: importsquery.NewGetHeldRowHandler(emptyInbox{})}.HeldRow(t.Context(), "t", uuid.New())
	require.ErrorIs(t, err, bulkimport.ErrHeldRowNotFound)

	_, err = bridges.HeldRows{Query: importsquery.NewGetHeldRowHandler(emptyInbox{err: errors.New("db down")})}.HeldRow(t.Context(), "t", uuid.New())
	require.Error(t, err)
	require.NotErrorIs(t, err, bulkimport.ErrHeldRowNotFound)
}

type namesOf struct{ asked [][]membership.ID }

func (n *namesOf) NamesOf(_ context.Context, _ tenant.ID, ids []membership.ID) ([]identityquery.MemberName, error) {
	n.asked = append(n.asked, ids)
	out := make([]identityquery.MemberName, len(ids))
	for i, id := range ids {
		out[i] = identityquery.MemberName{ID: id.String(), DisplayName: "n-" + id.String()}
	}
	return out, nil
}

// One call names at most MaxMemberNames ids: a longer list is asked in slices, and none asks nothing.
func TestMemberNames_AsksInSlices(t *testing.T) {
	t.Parallel()
	reader := &namesOf{}
	b := bridges.MemberNames{Query: identityquery.NewResolveMemberNamesHandler(reader)}
	ids := make([]string, identityquery.MaxMemberNames+5)
	for i := range ids {
		ids[i] = uuid.NewString()
	}
	got, err := b.MemberNames(t.Context(), tenancy.ID("t"), ids)
	require.NoError(t, err)
	require.Len(t, got, len(ids))
	require.Len(t, reader.asked, 2)
	require.Equal(t, "n-"+ids[0], got[ids[0]])

	got, err = b.MemberNames(t.Context(), tenancy.ID("t"), nil)
	require.NoError(t, err)
	require.Empty(t, got)
	require.Len(t, reader.asked, 2)
}
